package server

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// createHomeResponse is the wire shape returned when a home is created. The
// plaintext key is surfaced here exactly once; the frontend shows it with
// "write this down" guidance and it is never returned again.
type createHomeResponse struct {
	HomeNumber int    `json:"homeNumber"`
	Key        string `json:"key"`
	HomeName   string `json:"homeName"`
}

// createHomeRequest is the OPTIONAL body of POST /api/homes (PR-G7). Both
// fields are pointers so the handler can tell "absent" from "present":
//
//   - No body at all, or a field omitted/null: the legacy behavior for the
//     demo seed and older API clients — an unnamed home and/or a generated key.
//   - name present: it must be 1..50 characters after trimming (a blank name
//     is a 400, not an unnamed home), because the UI always sends one.
//   - key present: it must normalize to 8 hex characters (a blank key is a 400,
//     not a generated one), so a UI bug can never silently swap in a key the
//     member did not write down.
type createHomeRequest struct {
	Name *string `json:"name"`
	Key  *string `json:"key"`
}

// Create-home validation messages, shared by the handler's presence checks and
// the service's sentinel errors so both paths read the same to the member.
const (
	msgInvalidHomeName = "home name must be 1\u201350 characters"
	msgInvalidHouseKey = "house key must be 8 characters, 0\u20139 and A\u2013F"
)

// handleCreateHome creates a new home and returns its number plus the plaintext
// house key (shown once). It is part of the domain<->http translation layer:
// the service owns key generation and hashing; this handler only renders the
// one-time result.
//
// Create-home also AUTO-LOGS-IN the creator (PR-1 / D-PR-1): mirroring the
// login path, it asks the AuthService to issue an opaque Home Session for the
// freshly created home and sets it as an httpOnly cookie on the 201 response,
// so the browser lands inside the logged-in Home without a separate login step.
// The member name is "" at create time — the identity step ("who are you?")
// runs next and sets the remembered name on the session. A failure to
// mint/persist the session is fatal to create (without the cookie the creator
// could not stay authenticated), so surface a 500. The body still carries the
// one-time plaintext key.
//
// The body is optional (see createHomeRequest): an empty body creates an
// unnamed home with a generated key; a body with a name and/or key is
// validated (400 on a bad name or key) before anything is created. A client IP
// that has spent its create-home budget gets 429, like login.
func (s *Server) handleCreateHome(w http.ResponseWriter, r *http.Request) {
	var req createHomeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var name, key string
	if req.Name != nil {
		if models.NormalizeHomeName(*req.Name) == "" {
			writeError(w, http.StatusBadRequest, msgInvalidHomeName)
			return
		}
		name = *req.Name
	}
	if req.Key != nil {
		if models.NormalizeHouseKey(*req.Key) == "" {
			writeError(w, http.StatusBadRequest, msgInvalidHouseKey)
			return
		}
		key = *req.Key
	}
	created, err := s.deps.Home.CreateHome(r.Context(), name, models.HouseKey(key), clientIP(r, s.deps.ClientIPHeader))
	if err != nil {
		switch {
		case errors.Is(err, services.ErrThrottled):
			writeError(w, http.StatusTooManyRequests, "too many attempts, slow down")
		case errors.Is(err, services.ErrInvalidHomeName):
			writeError(w, http.StatusBadRequest, msgInvalidHomeName)
		case errors.Is(err, services.ErrInvalidHouseKey):
			writeError(w, http.StatusBadRequest, msgInvalidHouseKey)
		default:
			writeError(w, http.StatusInternalServerError, "could not create home")
		}
		return
	}

	token, err := s.deps.Auth.IssueSession(r.Context(), created.Number, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create home")
		return
	}
	setSessionCookie(w, token, s.deps.CookieSecure)
	writeJSON(w, http.StatusCreated, createHomeResponse{
		HomeNumber: int(created.Number),
		Key:        created.Key,
		HomeName:   created.Name,
	})
}

// loginRequest is the wire shape of a login attempt. The key is an 8-character
// alphanumeric string; any grouped display (e.g. "13A4-B82F") is a frontend-only
// concern and the server normalizes the key before verification. Name is
// OPTIONAL: if the browser already knows which member it is (a returning user
// restoring their remembered name), it may send it so the issued session starts
// with that name remembered; it is non-authenticating and "" is fine.
type loginRequest struct {
	HomeNumber int    `json:"homeNumber"`
	Key        string `json:"key"`
	Name       string `json:"name"`
}

// loginResponse echoes the authenticated home on success. The opaque session
// token is NOT in the body — it is set as an httpOnly cookie the browser cannot
// read — so the contract stays backward-compatible with the pre-session client.
type loginResponse struct {
	HomeNumber int    `json:"homeNumber"`
	HomeName   string `json:"homeName"` // "" for an unnamed home (PR-G7)
}

// handleLogin authenticates a login attempt against a home's stored key hash,
// translating the service's sentinel failure modes to HTTP status codes:
// throttled -> 429, invalid key -> 401. To avoid leaking which Home Numbers
// exist (PR-4), an UNKNOWN home number is NOT distinguished from a wrong key —
// Login returns ErrInvalidKey for both, so both yield 401 "invalid house key"
// here (there is no 404 "number not in service" on the login path; that tone
// remains on the dial path only). On success it asks the AuthService to issue
// an opaque Home Session token (carrying the optional remembered member name)
// and sets it as an httpOnly cookie so the browser stays authenticated across
// reloads (Req 18.1).
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	session, err := s.deps.Home.Login(r.Context(), models.HomeNumber(req.HomeNumber), models.HouseKey(req.Key), clientIP(r, s.deps.ClientIPHeader))
	if err != nil {
		switch {
		case errors.Is(err, services.ErrThrottled):
			writeError(w, http.StatusTooManyRequests, "too many attempts, slow down")
		case errors.Is(err, services.ErrInvalidKey):
			// Both a wrong key and an unknown home number arrive as
			// ErrInvalidKey (PR-4: no Home-existence leak), so both map to 401.
			writeError(w, http.StatusUnauthorized, "invalid house key")
		default:
			writeError(w, http.StatusInternalServerError, "login failed")
		}
		return
	}

	// Key verified: issue a session for the authenticated HOME and set it as an
	// httpOnly cookie. The member name (may be "") is remembered on the session
	// as non-authenticating convenience data so a reload restores it. A failure
	// to mint/persist the session is fatal to the login — without the cookie the
	// browser could not stay authenticated — so surface a 500.
	token, err := s.deps.Auth.IssueSession(r.Context(), session.Home, req.Name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "login failed")
		return
	}
	setSessionCookie(w, token, s.deps.CookieSecure)
	writeJSON(w, http.StatusOK, loginResponse{HomeNumber: int(session.Home), HomeName: session.HomeName})
}

// identifyMemberRequest is the wire shape of a "who are you?" identity step:
// the freeform name the member entered after login. HomeNumber is optional;
// the member is always created in the session's home, and a non-zero home that
// differs from it is refused.
type identifyMemberRequest struct {
	HomeNumber int    `json:"homeNumber"`
	Name       string `json:"name"`
}

// identifyMemberResponse echoes the established member identity.
type identifyMemberResponse struct {
	ID         string `json:"id"`
	HomeNumber int    `json:"homeNumber"`
	Name       string `json:"name"`
}

// handleIdentifyMember establishes a member identity for a home from a freeform
// name. A returning (home, name) pair resolves to the existing identity; a new
// name is accepted freeform. The name must be 1..100 characters after trimming
// (PR-7): an empty name and a too-long name both map to 400 so the frontend
// re-prompts, each with a message matching the specific failure (members have
// no password, so the name is the sole identity input).
//
// It runs behind withAuth and identifies the member in the session's home. A
// body homeNumber that is non-zero and differs is a 403, like requireHomeMatch,
// and the check never touches the store, so it does not reveal whether that
// home exists (PR-4).
func (s *Server) handleIdentifyMember(w http.ResponseWriter, r *http.Request) {
	session, ok := authedSession(r.Context())
	if !ok {
		// Defensive: only mounted behind withAuth. Fail closed.
		writeError(w, http.StatusUnauthorized, "not logged in")
		return
	}
	var req identifyMemberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.HomeNumber != 0 && models.HomeNumber(req.HomeNumber) != session.Home {
		writeError(w, http.StatusForbidden, "that is not your home")
		return
	}

	member, err := s.deps.Home.IdentifyMember(r.Context(), session.Home, req.Name)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrEmptyName):
			writeError(w, http.StatusBadRequest, "please enter a name")
		case errors.Is(err, services.ErrNameTooLong):
			writeError(w, http.StatusBadRequest, "name must be 1\u2013100 characters")
		default:
			writeError(w, http.StatusInternalServerError, "could not identify member")
		}
		return
	}
	writeJSON(w, http.StatusOK, identifyMemberResponse{
		ID:         string(member.ID),
		HomeNumber: int(member.Home),
		Name:       member.Name,
	})
}

// clientIP returns the client IP that keys the rate limiters. Only header,
// the one configured trusted header, is read (never X-Forwarded-For by
// default, since clients can set it): its first comma-separated entry that
// parses as an IP wins. Otherwise it is the connection IP without the port, so
// opening a new TCP connection does not buy a fresh budget.
func clientIP(r *http.Request, header string) string {
	if header != "" {
		for _, part := range strings.Split(r.Header.Get(header), ",") {
			if ip := net.ParseIP(strings.TrimSpace(part)); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
