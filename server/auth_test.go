package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// stubAuth is a configurable AuthService stand-in for the HTTP middleware /
// whoami / update-name tests. It resolves exactly one token to a fixed session
// and records UpdateSessionName calls so a test can assert the presenting token
// (and only it) was targeted. Everything else fails closed.
type stubAuth struct {
	token      string
	home       models.HomeNumber
	memberName string

	// updatedToken / updatedName capture the last UpdateSessionName args so a
	// test can assert exactly which session was changed.
	updatedToken string
	updatedName  string
}

func (s *stubAuth) IssueSession(context.Context, models.HomeNumber, string) (models.SessionToken, error) {
	return models.SessionToken{Plaintext: s.token, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (s *stubAuth) ResolveSession(_ context.Context, token string) (models.AuthSession, error) {
	if token == "" || token != s.token {
		return models.AuthSession{}, services.ErrSessionInvalid
	}
	return models.AuthSession{Home: s.home, MemberName: s.memberName, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (s *stubAuth) UpdateSessionName(_ context.Context, token string, name string) error {
	if token == "" || token != s.token {
		return services.ErrSessionInvalid
	}
	s.updatedToken = token
	s.updatedName = name
	s.memberName = name
	return nil
}

func (s *stubAuth) RevokeSession(context.Context, string) error { return nil }

// stubHome is a no-op HomeService whose ListContacts records whether it was
// reached, so a middleware test can assert a valid cookie actually falls
// through to the protected handler (and an invalid one never does).
type stubHome struct {
	reached bool

	// created is returned by CreateHome so a create-home test can assert the
	// response body (number + one-time key) and the issued session cookie. The
	// zero value stays compatible with tests that do not exercise CreateHome.
	created services.CreatedHome

	// loginErr, when non-nil, is returned by Login so a login handler test can
	// assert the HTTP status a given service sentinel maps to (e.g. an unknown
	// home arriving as ErrInvalidKey -> 401, PR-4). The zero value keeps Login
	// a success for tests that don't exercise failure paths.
	loginErr error
	// createErr, when non-nil, is returned by CreateHome so a create-home test
	// can assert how a service validation sentinel maps to HTTP (PR-G7).
	createErr error
	// createCalls / createName / createKey record the CreateHome invocations
	// so a test can assert what the handler passed through (or that it never
	// reached the service on a rejected body).
	createCalls int
	createName  string
	createKey   models.HouseKey
	createIP    string
	// homeName is returned by HomeName (the whoami header name, PR-G7).
	homeName string
	// renameErr / rekeyErr, when non-nil, are returned by RenameHome /
	// RekeyHome so a home-settings test can assert the HTTP mapping (PR-H4).
	// rekeyToken records the session token the handler asked to keep.
	renameErr  error
	rekeyErr   error
	rekeyCalls int
	rekeyToken string
	// identifyCalls / identifyHome record IdentifyMember invocations so a test
	// can assert no member is written on a rejected request (task 25.1).
	identifyCalls int
	identifyHome  models.HomeNumber
}

func (s *stubHome) CreateHome(_ context.Context, name string, key models.HouseKey, ip string) (services.CreatedHome, error) {
	s.createCalls++
	s.createName = name
	s.createKey = key
	s.createIP = ip
	if s.createErr != nil {
		return services.CreatedHome{}, s.createErr
	}
	return s.created, nil
}

func (s *stubHome) HomeName(context.Context, models.HomeNumber) (string, error) {
	return s.homeName, nil
}
func (s *stubHome) RenameHome(_ context.Context, _ models.HomeNumber, name string) (string, error) {
	if s.renameErr != nil {
		return "", s.renameErr
	}
	s.homeName = strings.TrimSpace(name)
	return s.homeName, nil
}
func (s *stubHome) RekeyHome(_ context.Context, _ models.HomeNumber, _, _ models.HouseKey, keep string, _ string) error {
	s.rekeyCalls++
	s.rekeyToken = keep
	return s.rekeyErr
}
func (s *stubHome) Login(context.Context, models.HomeNumber, models.HouseKey, string) (services.Session, error) {
	if s.loginErr != nil {
		return services.Session{}, s.loginErr
	}
	return services.Session{}, nil
}
func (s *stubHome) IdentifyMember(_ context.Context, home models.HomeNumber, name string) (models.Member, error) {
	s.identifyCalls++
	s.identifyHome = home
	return models.Member{ID: "m-1", Home: home, Name: name}, nil
}
func (s *stubHome) AddContact(context.Context, models.HomeNumber, string, models.HomeNumber) (models.Contact, error) {
	return models.Contact{}, nil
}
func (s *stubHome) ListContacts(context.Context, models.HomeNumber) ([]models.Contact, error) {
	s.reached = true
	return []models.Contact{}, nil
}
func (s *stubHome) UpdateContact(context.Context, models.HomeNumber, string, string, models.HomeNumber) (models.Contact, error) {
	return models.Contact{}, nil
}
func (s *stubHome) DeleteContact(context.Context, models.HomeNumber, string) error { return nil }

// newTestServer builds a Server with the given auth + home stubs and the no-op
// presence/call fakes, enough to exercise the HTTP routes end to end via its
// Handler().
func newTestServer(auth services.AuthService, home services.HomeService) *Server {
	return New(Deps{
		Home:             home,
		Presence:         newFakePresence(),
		Call:             fakeCall{},
		Auth:             auth,
		AllowedWSOrigins: []string{"localhost"},
	})
}

// cookieHeader builds a request Cookie header carrying the session token.
func cookieHeader(token string) string {
	return sessionCookieName + "=" + token
}

// TestProtectedRouteAuth asserts a protected per-home route is gated on a valid
// Home Session cookie: a valid cookie resolves and reaches the handler, while a
// missing or invalid cookie fails closed with 401 before the handler runs.
func TestProtectedRouteAuth(t *testing.T) {
	const home = models.HomeNumber(10042)

	tests := []struct {
		name        string
		cookie      string
		wantStatus  int
		wantReached bool
	}{
		{name: "valid cookie reaches handler", cookie: "tok", wantStatus: http.StatusOK, wantReached: true},
		{name: "missing cookie is 401", cookie: "", wantStatus: http.StatusUnauthorized, wantReached: false},
		{name: "invalid cookie is 401", cookie: "bogus", wantStatus: http.StatusUnauthorized, wantReached: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := &stubAuth{token: "tok", home: home, memberName: "alice"}
			h := &stubHome{}
			srv := newTestServer(auth, h)

			req := httptest.NewRequest(http.MethodGet, "/api/homes/10042/phonebook", nil)
			if tt.cookie != "" {
				req.Header.Set("Cookie", cookieHeader(tt.cookie))
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if h.reached != tt.wantReached {
				t.Fatalf("handler reached = %v, want %v", h.reached, tt.wantReached)
			}
		})
	}
}

// TestProtectedRouteHomeMismatch asserts a session authenticated for one home
// cannot act on a DIFFERENT home by changing the URL: the valid cookie resolves
// but the {home} path segment does not match the session's home, so the request
// fails closed with 403 and never reaches the handler.
func TestProtectedRouteHomeMismatch(t *testing.T) {
	auth := &stubAuth{token: "tok", home: models.HomeNumber(10001), memberName: "alice"}
	h := &stubHome{}
	srv := newTestServer(auth, h)

	req := httptest.NewRequest(http.MethodGet, "/api/homes/19999/phonebook", nil)
	req.Header.Set("Cookie", cookieHeader("tok"))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
	if h.reached {
		t.Fatal("handler was reached for a mismatched home; expected it to be blocked")
	}
}

// TestWhoami asserts the whoami endpoint returns the authenticated home and
// remembered member name for a valid cookie, and 401 otherwise.
func TestWhoami(t *testing.T) {
	tests := []struct {
		name       string
		cookie     string
		wantStatus int
		wantBody   string
	}{
		{
			name:       "valid cookie returns home and name",
			cookie:     "tok",
			wantStatus: http.StatusOK,
			wantBody:   `"homeNumber":10077`,
		},
		{
			name:       "missing cookie is 401",
			cookie:     "",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid cookie is 401",
			cookie:     "nope",
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := &stubAuth{token: "tok", home: models.HomeNumber(10077), memberName: "ghostface"}
			srv := newTestServer(auth, &stubHome{homeName: "The Addams"})

			req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
			if tt.cookie != "" {
				req.Header.Set("Cookie", cookieHeader(tt.cookie))
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantStatus == http.StatusOK {
				body := rec.Body.String()
				if !strings.Contains(body, tt.wantBody) {
					t.Fatalf("body %q does not contain %q", body, tt.wantBody)
				}
				if !strings.Contains(body, `"memberName":"ghostface"`) {
					t.Fatalf("body %q missing remembered member name", body)
				}
				// PR-G7: whoami carries the home name for the header.
				if !strings.Contains(body, `"homeName":"The Addams"`) {
					t.Fatalf("body %q missing home name", body)
				}
			}
		})
	}
}

// TestUpdateSessionName asserts the update-name endpoint changes the remembered
// name on the presenting session only (keyed by the presented token) and 401s
// on an invalid/missing cookie.
func TestUpdateSessionName(t *testing.T) {
	t.Run("valid cookie updates this session", func(t *testing.T) {
		auth := &stubAuth{token: "tok", home: models.HomeNumber(10001), memberName: ""}
		srv := newTestServer(auth, &stubHome{})

		req := httptest.NewRequest(http.MethodPut, "/api/session/name", strings.NewReader(`{"name":"morticia"}`))
		req.Header.Set("Cookie", cookieHeader("tok"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusNoContent, rec.Body.String())
		}
		if auth.updatedToken != "tok" {
			t.Fatalf("updated token = %q, want the presenting token %q", auth.updatedToken, "tok")
		}
		if auth.updatedName != "morticia" {
			t.Fatalf("updated name = %q, want %q", auth.updatedName, "morticia")
		}
	})

	t.Run("invalid cookie is 401 and updates nothing", func(t *testing.T) {
		auth := &stubAuth{token: "tok", home: models.HomeNumber(10001)}
		srv := newTestServer(auth, &stubHome{})

		req := httptest.NewRequest(http.MethodPut, "/api/session/name", strings.NewReader(`{"name":"x"}`))
		req.Header.Set("Cookie", cookieHeader("wrong"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
		}
		if auth.updatedToken != "" {
			t.Fatal("UpdateSessionName should not have been invoked for an invalid cookie")
		}
	})
}

// TestLoginSetsSessionCookie asserts a successful login issues a session and
// sets it as an httpOnly, SameSite=Lax, path-scoped cookie on the response.
func TestLoginSetsSessionCookie(t *testing.T) {
	auth := &stubAuth{token: "minted-token", home: models.HomeNumber(10001)}
	srv := newTestServer(auth, &stubHome{})

	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"homeNumber":10001,"key":"13A4B82F"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	var found *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			found = c
			break
		}
	}
	if found == nil {
		t.Fatalf("login did not set the %q cookie", sessionCookieName)
	}
	if found.Value != "minted-token" {
		t.Fatalf("cookie value = %q, want the issued token", found.Value)
	}
	if !found.HttpOnly {
		t.Fatal("session cookie must be HttpOnly")
	}
	if found.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie SameSite = %v, want Lax", found.SameSite)
	}
	if found.Path != "/" {
		t.Fatalf("session cookie Path = %q, want /", found.Path)
	}
}

// TestSessionCookieSecureFlag asserts the session cookie's Secure attribute
// follows Deps.CookieSecure (PARTYLINE_COOKIE_SECURE) on every route that sets
// or clears it: login, create-home, and logout.
func TestSessionCookieSecureFlag(t *testing.T) {
	routes := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "login", method: http.MethodPost, path: "/api/login", body: `{"homeNumber":10001,"key":"13A4B82F"}`},
		{name: "create home", method: http.MethodPost, path: "/api/homes"},
		{name: "logout", method: http.MethodPost, path: "/api/logout"},
	}

	for _, secure := range []bool{false, true} {
		for _, rt := range routes {
			t.Run(fmt.Sprintf("%s secure=%v", rt.name, secure), func(t *testing.T) {
				auth := &stubAuth{token: "minted-token", home: models.HomeNumber(10001)}
				srv := New(Deps{
					Home:         &stubHome{},
					Presence:     newFakePresence(),
					Call:         fakeCall{},
					Auth:         auth,
					CookieSecure: secure,
				})

				req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)

				var found *http.Cookie
				for _, c := range rec.Result().Cookies() {
					if c.Name == sessionCookieName {
						found = c
						break
					}
				}
				if found == nil {
					t.Fatalf("%s did not write the %q cookie (status %d)", rt.path, sessionCookieName, rec.Code)
				}
				if found.Secure != secure {
					t.Fatalf("cookie Secure = %v, want %v", found.Secure, secure)
				}
			})
		}
	}
}

// TestLoginErrorStatusMapping asserts how the login handler maps the service's
// sentinel failures to HTTP status codes. Per PR-4 the handler no longer has a
// 404 "number not in service" branch: an UNKNOWN home number surfaces from the
// service as ErrInvalidKey and must yield 401 "invalid house key" — identical
// to a wrong key — so the HTTP layer leaks no Home existence. A throttled
// attempt still maps to 429. In every error case NO session cookie is set.
func TestLoginErrorStatusMapping(t *testing.T) {
	tests := []struct {
		name       string
		loginErr   error
		wantStatus int
		wantBody   string
	}{
		{
			// Unknown home arrives as ErrInvalidKey (PR-4: no existence leak)
			// and must be indistinguishable from a wrong key at the HTTP layer.
			name:       "unknown home number returns 401 invalid key (no existence leak)",
			loginErr:   services.ErrInvalidKey,
			wantStatus: http.StatusUnauthorized,
			wantBody:   "invalid house key",
		},
		{
			name:       "wrong key returns 401 invalid key",
			loginErr:   services.ErrInvalidKey,
			wantStatus: http.StatusUnauthorized,
			wantBody:   "invalid house key",
		},
		{
			name:       "throttled returns 429",
			loginErr:   services.ErrThrottled,
			wantStatus: http.StatusTooManyRequests,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := &stubAuth{token: "minted-token", home: models.HomeNumber(10001)}
			srv := newTestServer(auth, &stubHome{loginErr: tt.loginErr})

			req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"homeNumber":99999,"key":"13A4B82F"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantBody != "" && !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("body = %q, want it to contain %q", rec.Body.String(), tt.wantBody)
			}
			// Never leak a "number not in service" tone on the login path.
			if strings.Contains(rec.Body.String(), "not in service") {
				t.Fatalf("login error body %q must not reveal number-not-in-service", rec.Body.String())
			}
			for _, c := range rec.Result().Cookies() {
				if c.Name == sessionCookieName {
					t.Fatal("no session cookie should be set on a failed login")
				}
			}
		})
	}
}

// TestServeWSRequiresSessionCookie asserts the WebSocket upgrade is refused when
// no valid session cookie is presented and accepted (reaching Join with the
// authenticated home) when one is.
func TestServeWSRequiresSessionCookie(t *testing.T) {
	const home = models.HomeNumber(10055)

	tests := []struct {
		name        string
		cookie      string
		wantUpgrade bool
	}{
		{name: "valid cookie upgrades and joins", cookie: "good-token", wantUpgrade: true},
		{name: "missing cookie is refused", cookie: "", wantUpgrade: false},
		{name: "invalid cookie is refused", cookie: "bad-token", wantUpgrade: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			presence := newFakePresence()
			auth := fakeAuth{token: "good-token", home: home, memberName: "alice"}
			hub := NewHub(presence, fakeCall{}, auth, OriginPolicy{Allowed: []string{"localhost", "127.0.0.1"}}, testLiveKitPublicURL)

			ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
			defer ts.Close()

			// Carry the canonical ?member= id the browser always sends; the
			// HOME is still authenticated from the cookie, which is what this
			// test exercises.
			wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?member=" + aliceMemberID

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			header := http.Header{"Origin": {"http://localhost"}}
			if tt.cookie != "" {
				header.Set("Cookie", cookieHeader(tt.cookie))
			}

			conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header})
			if resp != nil && resp.Body != nil {
				defer func() { _ = resp.Body.Close() }()
			}

			if tt.wantUpgrade {
				if err != nil {
					t.Fatalf("valid cookie: Dial failed: %v", err)
				}
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

				select {
				case <-presence.joinCh:
				case <-time.After(2 * time.Second):
					t.Fatal("valid cookie: upgrade succeeded but Join was never invoked")
				}
				gotHome, joined := presence.didJoin()
				if !joined || gotHome != home {
					t.Fatalf("valid cookie: Join home = %d (joined=%v), want %d", gotHome, joined, home)
				}
			} else {
				if err == nil {
					_ = conn.Close(websocket.StatusNormalClosure, "")
					t.Fatal("expected handshake to fail without a valid cookie")
				}
				if resp != nil && resp.StatusCode == http.StatusSwitchingProtocols {
					t.Fatalf("expected non-101, got %d", resp.StatusCode)
				}
				if resp != nil && resp.StatusCode != http.StatusUnauthorized {
					t.Logf("refused upgrade status = %d (expected 401)", resp.StatusCode)
				}
				if _, joined := presence.didJoin(); joined {
					t.Fatal("Join was invoked but the upgrade should have been refused")
				}
			}
		})
	}
}

// recordingAuth is an AuthService stand-in for the logout tests. It records the
// exact token passed to RevokeSession so a test can assert ONLY the presenting
// browser's token was revoked (and that other sessions are never targeted).
type recordingAuth struct {
	revokedToken  string
	revokeCalls   int
	resolvedToken string
}

func (r *recordingAuth) IssueSession(context.Context, models.HomeNumber, string) (models.SessionToken, error) {
	return models.SessionToken{}, nil
}

func (r *recordingAuth) ResolveSession(_ context.Context, token string) (models.AuthSession, error) {
	r.resolvedToken = token
	return models.AuthSession{}, services.ErrSessionInvalid
}

func (r *recordingAuth) UpdateSessionName(context.Context, string, string) error { return nil }

func (r *recordingAuth) RevokeSession(_ context.Context, token string) error {
	r.revokeCalls++
	r.revokedToken = token
	return nil
}

// TestLogout asserts "Leave Home" revokes ONLY the presenting browser's token
// and clears the session cookie (MaxAge <= 0), returning 204. The route is not
// behind withAuth, so even a missing/invalid cookie still clears and succeeds
// idempotently.
func TestLogout(t *testing.T) {
	tests := []struct {
		name       string
		cookie     string
		wantRevoke string
	}{
		{name: "revokes the presented token and clears the cookie", cookie: "my-token", wantRevoke: "my-token"},
		{name: "idempotent with no cookie still clears and 204s", cookie: "", wantRevoke: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := &recordingAuth{}
			srv := newTestServer(auth, &stubHome{})

			req := httptest.NewRequest(http.MethodPost, "/api/logout", nil)
			if tt.cookie != "" {
				req.Header.Set("Cookie", cookieHeader(tt.cookie))
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusNoContent, rec.Body.String())
			}
			// Only the presenting browser's token is revoked (per-session, so no
			// other session of the same home is touched).
			if auth.revokeCalls != 1 {
				t.Fatalf("RevokeSession called %d times, want exactly 1", auth.revokeCalls)
			}
			if auth.revokedToken != tt.wantRevoke {
				t.Fatalf("revoked token = %q, want %q", auth.revokedToken, tt.wantRevoke)
			}
			// The session cookie must be cleared: same name, MaxAge <= 0.
			var cleared *http.Cookie
			for _, c := range rec.Result().Cookies() {
				if c.Name == sessionCookieName {
					cleared = c
					break
				}
			}
			if cleared == nil {
				t.Fatalf("logout did not write the %q cookie to clear it", sessionCookieName)
			}
			if cleared.MaxAge > 0 {
				t.Fatalf("cleared cookie MaxAge = %d, want <= 0", cleared.MaxAge)
			}
			if cleared.Value != "" {
				t.Fatalf("cleared cookie value = %q, want empty", cleared.Value)
			}
			if cleared.Path != "/" {
				t.Fatalf("cleared cookie Path = %q, want / (must match set cookie)", cleared.Path)
			}
		})
	}
}
