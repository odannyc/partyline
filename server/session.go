package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/odannyc/partyline/partyline/services"
)

// sessionResponse is the wire shape of the whoami endpoint: the authenticated
// home plus the name remembered on this session (may be "" when the member has
// not identified yet). The frontend uses it on app load to restore the
// logged-in home AND the typed name without re-prompting for the House Key.
type sessionResponse struct {
	HomeNumber int    `json:"homeNumber"`
	MemberName string `json:"memberName"`
	// HomeName is the home's display name for the header ("" for an unnamed
	// home, PR-G7).
	HomeName string `json:"homeName"`
}

// updateSessionNameRequest is the wire shape for setting/changing the remembered
// member name on the presenting session. Authentication stays Home-scoped; the
// name is non-authenticating convenience data, so this never re-authenticates.
type updateSessionNameRequest struct {
	Name string `json:"name"`
}

// handleWhoami returns the authenticated home and remembered member name for a
// valid session cookie (Req 18.4). It is mounted behind withAuth, so by the
// time it runs the session is already resolved and in context; an invalid or
// missing cookie is turned into a 401 by the middleware before this handler
// ever runs.
func (s *Server) handleWhoami(w http.ResponseWriter, r *http.Request) {
	session, ok := authedSession(r.Context())
	if !ok {
		// Defensive: handleWhoami is only mounted behind withAuth.
		writeError(w, http.StatusUnauthorized, "not logged in")
		return
	}
	// The home name is display-only, so a failed lookup degrades to "" (the
	// header shows the number alone) instead of failing session restore.
	homeName, err := s.deps.Home.HomeName(r.Context(), session.Home)
	if err != nil {
		homeName = ""
	}
	writeJSON(w, http.StatusOK, sessionResponse{
		HomeNumber: int(session.Home),
		MemberName: session.MemberName,
		HomeName:   homeName,
	})
}

// handleUpdateSessionName sets/changes the remembered member name on the
// presenting session ONLY, without re-authenticating (Req 18.10). It reads the
// token straight from the cookie (rather than a context home) because the
// AuthService keys the update by the exact presenting token, so it can only
// ever touch this one browser's session. An invalid/expired cookie yields 401.
func (s *Server) handleUpdateSessionName(w http.ResponseWriter, r *http.Request) {
	var req updateSessionNameRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := s.deps.Auth.UpdateSessionName(r.Context(), sessionTokenFromRequest(r), req.Name); err != nil {
		if errors.Is(err, services.ErrSessionInvalid) {
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not update session name")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleLogout implements "Leave Home" (Req 18.6): it revokes ONLY the
// presenting browser's session server-side and clears that browser's session
// cookie. It is deliberately NOT mounted behind withAuth — logging out an
// already-invalid or expired session must still succeed and clear the cookie —
// and because RevokeSession is keyed by the presented token's hash, it only
// ever deletes this one browser's row, leaving every other session of the same
// home untouched (Req 18.9). Revoking an empty/unknown token is an idempotent
// no-op, so the handler always clears the cookie and returns 204.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	// Best-effort revoke: an unknown/empty token is a harmless no-op. A real
	// store error (not a missing token) still shouldn't strand the browser with
	// a cookie it can't use, so we always clear the cookie regardless.
	_ = s.deps.Auth.RevokeSession(r.Context(), sessionTokenFromRequest(r))
	clearSessionCookie(w, s.deps.CookieSecure)
	w.WriteHeader(http.StatusNoContent)
}
