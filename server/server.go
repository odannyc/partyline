// Package server is the outermost application layer: HTTP handlers, middleware,
// the WebSocket hub, and the domain<->http translation that sits between the
// wire format and the services. It depends on partyline/services (and through
// them, models) but services never import server — the onion's dependencies
// point inward.
//
// The concrete services are injected from cmd/server/main.go; server never
// constructs its own dependencies.
package server

import (
	"encoding/json"
	"net/http"

	"github.com/odannyc/partyline/partyline/services"
)

// Deps bundles the services the HTTP layer orchestrates. They are constructed
// at the composition root and injected into New.
type Deps struct {
	Home     services.HomeService
	Presence services.PresenceService
	Call     services.CallService
	Machine  services.MachineService
	// Auth owns the authenticated Home Session (Requirement 18). It is injected
	// here at the composition root so the onion wiring is complete; the login
	// cookie, auth middleware, and whoami/logout endpoints that consume it land
	// in tasks 9.2/9.3.
	Auth services.AuthService

	// AllowedWSOrigins is the allowlist of origin host patterns the WebSocket
	// hub authorizes on the upgrade handshake (coder/websocket OriginPatterns
	// form). It is resolved from config at the composition root and injected
	// inward; the server never reads config itself.
	AllowedWSOrigins []string

	// WSAllowPrivateLAN additionally authorizes any loopback or RFC1918-private
	// IP origin (any port) on the WebSocket upgrade. From config
	// (PARTYLINE_WS_ALLOW_PRIVATE_LAN); off by default, on in local compose.
	WSAllowPrivateLAN bool

	// CookieSecure sets the Secure attribute on the session cookie. From
	// config (PARTYLINE_COOKIE_SECURE); on in production over HTTPS.
	CookieSecure bool

	// LiveKitPublicURL is the browser-facing LiveKit URL the hub sends with
	// every JOIN_ROOM (PR-F4). From config (PARTYLINE_LIVEKIT_PUBLIC_URL); it
	// is distinct from the backend's own server-to-server LiveKit URL.
	LiveKitPublicURL string

	// WebDir is the directory of the built frontend (PR-F2). When non-empty
	// the server also serves the SPA from it as the lowest-precedence route,
	// with index.html as the fallback for client-side routes. Empty (the
	// default, e.g. in unit tests and `go run`) registers no catch-all. From
	// config (PARTYLINE_WEB_DIR); the container image sets it to its own
	// asset directory.
	WebDir string
	// ClientIPHeader names the only request header trusted for the client IP
	// used by the rate limiters. From config (PARTYLINE_CLIENT_IP_HEADER);
	// empty uses the connection IP.
	ClientIPHeader string
}

// Server holds injected dependencies and exposes an http.Handler.
type Server struct {
	deps Deps
	mux  *http.ServeMux
	hub  *Hub
}

// New constructs a Server with its routes registered, including the WebSocket
// hub. The hub drives the presence service and is wired back in as the service's
// broadcaster (the two have a mutual dependency); when the presence service
// supports late-bound broadcasting, New completes that wiring here so the
// composition root does not have to.
func New(deps Deps) *Server {
	s := &Server{deps: deps, mux: http.NewServeMux()}
	s.hub = NewHub(deps.Presence, deps.Call, deps.Auth, OriginPolicy{
		Allowed:         deps.AllowedWSOrigins,
		AllowPrivateLAN: deps.WSAllowPrivateLAN,
	}, deps.LiveKitPublicURL)
	// Close the presence <-> hub loop: the service broadcasts "who's home"
	// through the hub, and the hub drives the service on connect/heartbeat/
	// disconnect. The service exposes a late broadcaster setter so it can be
	// constructed before the hub exists.
	if b, ok := deps.Presence.(interface {
		SetBroadcaster(services.PresenceBroadcaster)
	}); ok {
		b.SetBroadcaster(s.hub)
	}
	// Close the call <-> hub loop the same way: the call service fans out RING /
	// CALL_STATE / ON_THE_LINE through the hub, and the hub drives the service
	// on DIAL / PICKUP / HANGUP. The service exposes a late setter so it can be
	// built before the hub exists.
	if b, ok := deps.Call.(interface {
		SetCallBroadcaster(services.CallBroadcaster)
	}); ok {
		b.SetCallBroadcaster(s.hub)
	}
	// Close the machine <-> hub loop: the machine service pushes the
	// message-waiting indicator through the hub when a voicemail upload writes
	// a new inbox message. The service exposes a late setter so it can be built
	// before the hub exists.
	if b, ok := deps.Machine.(interface {
		SetMachineBroadcaster(services.MachineBroadcaster)
	}); ok {
		b.SetMachineBroadcaster(s.hub)
	}
	s.routes()
	return s
}

// Handler returns the root http.Handler with middleware applied.
func (s *Server) Handler() http.Handler {
	return withRecovery(withRequestLogging(s.mux))
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("POST /api/homes", s.handleCreateHome)
	s.mux.HandleFunc("POST /api/login", s.handleLogin)
	// Identify ("who are you?") is a protected Home operation: the member is
	// created in the SESSION's home, so a missing cookie is a 401 and no
	// member is written (task 25.1, PR-4).
	s.mux.HandleFunc("POST /api/members", s.withAuth(s.handleIdentifyMember))
	// Session (whoami) + remembered-name update. whoami restores the logged-in
	// home and typed name on app load; the name update lets a member set/change
	// the name on their own session without re-authenticating (Req 18.4, 18.10).
	// Both sit behind withAuth so a missing/invalid cookie is a 401 (Req 18.5).
	s.mux.HandleFunc("GET /api/session", s.withAuth(s.handleWhoami))
	s.mux.HandleFunc("PUT /api/session/name", s.withAuth(s.handleUpdateSessionName))
	// Logout ("Leave Home", Req 18.6): revoke ONLY the presenting browser's
	// session and clear its cookie. Deliberately NOT behind withAuth so logging
	// out an already-invalid session still succeeds idempotently and clears the
	// cookie; RevokeSession is keyed by the presented token so it never touches
	// another browser's session (Req 18.9).
	s.mux.HandleFunc("POST /api/logout", s.handleLogout)
	// Phonebook CRUD, scoped per owning home via the {home} path segment so one
	// home's contacts are never reachable from another (the phonebook is
	// per-home, not a global directory). These are PROTECTED Home operations:
	// withAuth requires a valid session (401 otherwise, Req 18.5) and
	// requireHomeMatch asserts the session's home equals the {home} path so a
	// session for home A can never mutate home B.
	// Home settings (PR-H4): rename the home and replace its house key. Both
	// are protected per-home operations; rekey keeps the presenting session
	// and revokes every other login of the home.
	s.mux.HandleFunc("PATCH /api/homes/{home}", s.protectedHome(s.handleRenameHome))
	s.mux.HandleFunc("POST /api/homes/{home}/rekey", s.protectedHome(s.handleRekeyHome))
	s.mux.HandleFunc("GET /api/homes/{home}/phonebook", s.protectedHome(s.handleListContacts))
	s.mux.HandleFunc("POST /api/homes/{home}/phonebook", s.protectedHome(s.handleAddContact))
	s.mux.HandleFunc("PUT /api/homes/{home}/phonebook/{id}", s.protectedHome(s.handleUpdateContact))
	s.mux.HandleFunc("DELETE /api/homes/{home}/phonebook/{id}", s.protectedHome(s.handleDeleteContact))
	// Answering-machine greeting upload: the recorder posts the raw recorded
	// clip (MediaRecorder MIME type in Content-Type); the service validates and
	// replaces the home's single greeting (Req 13.2, 13.3, 13.4). Protected.
	s.mux.HandleFunc("PUT /api/homes/{home}/greeting", s.protectedHome(s.handleSaveGreeting))
	// Load and reset the greeting (PR-H1): GET streams the custom greeting
	// (404 when the home uses the default), DELETE returns the home to the
	// default prompt. Protected.
	s.mux.HandleFunc("GET /api/homes/{home}/greeting", s.protectedHome(s.handleGetGreeting))
	s.mux.HandleFunc("DELETE /api/homes/{home}/greeting", s.protectedHome(s.handleDeleteGreeting))
	// Answering-machine inbox, scoped per owning home via the {home} path
	// segment: any present member can list/play/delete the household's
	// messages (Req 15.1–15.3). Play streams the recorded audio and marks the
	// message played; both play and delete recompute the message-waiting
	// indicator (Req 15.4, 15.5). Protected per-home operations.
	s.mux.HandleFunc("GET /api/homes/{home}/messages", s.protectedHome(s.handleListMessages))
	s.mux.HandleFunc("GET /api/homes/{home}/messages/{id}/audio", s.protectedHome(s.handlePlayMessage))
	s.mux.HandleFunc("DELETE /api/homes/{home}/messages/{id}", s.protectedHome(s.handleDeleteMessage))
	// Voicemail (PR-F6): after MACHINE_ANSWERED the caller's browser fetches
	// the callee's greeting and uploads its recording. Authenticated by the
	// single-use voicemail token in the path, NOT the session cookie (the
	// caller is logged in to another home), so these are deliberately outside
	// withAuth and the home-match guard. The token grants only these two
	// operations on one callee home.
	s.mux.HandleFunc("GET /api/voicemail/{token}/greeting", s.handleVoicemailGreeting)
	s.mux.HandleFunc("POST /api/voicemail/{token}/message", s.handleVoicemailMessage)
	// The WebSocket endpoint carries presence heartbeats and (in later tasks)
	// ring/call signaling. It is scoped per (home, member) via query params.
	s.mux.HandleFunc("/ws", s.hub.ServeWS)
	// The built frontend (PR-F2): "/" is the least specific pattern, so every
	// route above wins and only otherwise-unmatched requests reach the SPA
	// handler. It is registered without a method because a "GET /" pattern
	// would conflict with the method-less "/ws" pattern; the handler enforces
	// GET/HEAD itself and keeps unmatched /api/ paths as JSON 404s.
	if s.deps.WebDir != "" {
		s.mux.Handle("/", newSPAHandler(s.deps.WebDir))
	}
}

// handleHealth reports liveness. It performs no I/O and is safe to call before
// the rest of the system is wired.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// writeJSON is part of the domain<->http translation layer: it renders a value
// as JSON with the given status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError renders a JSON error envelope with the given status code. It keeps
// the wire error shape consistent across handlers.
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
