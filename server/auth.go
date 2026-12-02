package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// sessionCookieName is the name of the httpOnly cookie that carries the opaque
// Home Session token. The server mints it on a successful login and reads it
// back on protected requests and the WebSocket upgrade; the browser never sees
// its value from JavaScript (HttpOnly) and it is scoped to the whole app
// (Path="/").
const sessionCookieName = "partyline_session"

// authContextKey is the private context key under which a resolved AuthSession
// is stashed by withAuth so downstream handlers can read the authenticated home
// and remembered name without re-resolving the cookie. It is unexported so no
// other package can collide with or forge it.
type authContextKey struct{}

// authedSession returns the AuthSession attached to the request context by
// withAuth, or ok=false when the request did not pass through the auth
// middleware (or the cookie did not resolve). Handlers mounted behind withAuth
// can rely on ok=true.
func authedSession(ctx context.Context) (models.AuthSession, bool) {
	session, ok := ctx.Value(authContextKey{}).(models.AuthSession)
	return session, ok
}

// sessionTokenFromRequest reads the opaque session token from the request's
// session cookie. It returns "" when the cookie is absent; an absent/empty
// token fails closed at ResolveSession (ErrSessionInvalid), so callers treat ""
// the same as an invalid token.
func sessionTokenFromRequest(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// setSessionCookie writes the Home Session token as an httpOnly, SameSite=Lax,
// path-scoped cookie whose lifetime matches the token's absolute expiry.
//
// secure sets the cookie's Secure attribute. It comes from configuration
// (PARTYLINE_COOKIE_SECURE via Deps.CookieSecure), never from the request:
// production serves over HTTPS and turns it on; local development serves plain
// HTTP and leaves it off, because a browser silently drops a Secure cookie on
// an http:// origin, which would break session restore. SameSite=Lax gives
// CSRF protection for the state-changing routes either way.
func setSessionCookie(w http.ResponseWriter, token models.SessionToken, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token.Plaintext,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Expires:  token.ExpiresAt,
		MaxAge:   int(time.Until(token.ExpiresAt).Seconds()),
	})
}

// clearSessionCookie clears the Home Session cookie by writing a cookie with
// the SAME Name and Path as setSessionCookie but an expired/zero lifetime
// (MaxAge < 0 → delete now, and Expires in the past for older browsers). The
// Name/Path MUST match the set cookie or the browser keeps the original; it is
// written on logout so the browser drops its session token even when the token
// was already invalid server-side (the clear is an idempotent no-op either
// way). secure mirrors setSessionCookie so the clearing cookie carries the same
// attributes as the one it replaces.
func clearSessionCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
	})
}

// withAuth gates a protected handler on a valid Home Session. It reads the
// session cookie, resolves it through the AuthService, and on success stashes
// the resolved AuthSession in the request context (so the handler can read the
// authenticated home and remembered name) before calling next. A missing or
// unresolvable cookie fails CLOSED with 401 — an unresolvable token is never
// treated as a partial or implicit login.
func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, err := s.deps.Auth.ResolveSession(r.Context(), sessionTokenFromRequest(r))
		if err != nil {
			if errors.Is(err, services.ErrSessionInvalid) {
				writeError(w, http.StatusUnauthorized, "not logged in")
				return
			}
			writeError(w, http.StatusInternalServerError, "could not resolve session")
			return
		}
		ctx := context.WithValue(r.Context(), authContextKey{}, session)
		next(w, r.WithContext(ctx))
	}
}

// protectedHome composes the two guards every per-home route needs: withAuth
// (a valid session cookie, else 401) and then requireHomeMatch (the session's
// home equals the {home} path segment, else 403). It keeps routes() readable
// and ensures no per-home handler is ever accidentally mounted without both
// checks.
func (s *Server) protectedHome(next http.HandlerFunc) http.HandlerFunc {
	return s.withAuth(requireHomeMatch(next))
}

// requireHomeMatch wraps a per-home handler so the authenticated session's home
// must equal the {home} path segment. This is the safer default for the
// per-home routes: a session authenticated for home A must never be able to
// read or mutate home B simply by changing the URL. It runs AFTER withAuth, so
// the session is already in context; a mismatch fails closed with 403.
func requireHomeMatch(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		home, ok := homeNumberFromPath(w, r)
		if !ok {
			return
		}
		session, ok := authedSession(r.Context())
		if !ok {
			// Defensive: requireHomeMatch is only ever mounted behind withAuth,
			// so a missing session here means a wiring bug. Fail closed.
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		if session.Home != home {
			writeError(w, http.StatusForbidden, "that is not your home")
			return
		}
		next(w, r)
	}
}
