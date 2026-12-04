package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// failingIssueAuth is an AuthService stand-in whose IssueSession always fails,
// used to assert the create-home path treats a session-mint failure as fatal
// (500) and never leaks the one-time key. Every other method fails closed.
type failingIssueAuth struct{}

func (failingIssueAuth) IssueSession(context.Context, models.HomeNumber, string) (models.SessionToken, error) {
	return models.SessionToken{}, errors.New("issue failed")
}

func (failingIssueAuth) ResolveSession(context.Context, string) (models.AuthSession, error) {
	return models.AuthSession{}, services.ErrSessionInvalid
}

func (failingIssueAuth) UpdateSessionName(context.Context, string, string) error {
	return services.ErrSessionInvalid
}

func (failingIssueAuth) RevokeSession(context.Context, string) error { return nil }

// TestCreateHomeAutoLogin asserts the create-home path auto-logs-in the creator
// (PR-1 / D-PR-1): a successful POST /api/homes issues a session and sets it as
// an httpOnly, SameSite=Lax, path-scoped cookie on the 201 response, while the
// body still returns the one-time plaintext key and the new home number.
func TestCreateHomeAutoLogin(t *testing.T) {
	const (
		home = models.HomeNumber(12345)
		key  = "13A4B82F"
	)
	auth := &stubAuth{token: "minted-token", home: home}
	h := &stubHome{created: services.CreatedHome{Number: home, Key: key}}
	srv := newTestServer(auth, h)

	req := httptest.NewRequest(http.MethodPost, "/api/homes", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusCreated, rec.Body.String())
	}

	// The body carries the new home number and the one-time plaintext key.
	var body createHomeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	if body.HomeNumber != int(home) {
		t.Fatalf("homeNumber = %d, want %d", body.HomeNumber, int(home))
	}
	if body.Key != key {
		t.Fatalf("key = %q, want %q (the one-time plaintext key)", body.Key, key)
	}

	// Auto-login: the issued session must be set as the session cookie, with the
	// same httpOnly / SameSite=Lax / Path=/ attributes as the login path.
	var found *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			found = c
			break
		}
	}
	if found == nil {
		t.Fatalf("create did not set the %q cookie (no auto-login)", sessionCookieName)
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

// TestCreateHomeSessionFailureIs500 asserts that when issuing the auto-login
// session fails, create-home surfaces a 500 and does not leak the one-time key
// in a success response (mirroring the login path's fatal-session behavior).
func TestCreateHomeSessionFailureIs500(t *testing.T) {
	h := &stubHome{created: services.CreatedHome{Number: models.HomeNumber(12345), Key: "13A4B82F"}}
	srv := newTestServer(failingIssueAuth{}, h)

	req := httptest.NewRequest(http.MethodPost, "/api/homes", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "13A4B82F") {
		t.Fatal("one-time key must not be returned when auto-login fails")
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			t.Fatal("no session cookie should be set when auto-login fails")
		}
	}
}

// TestCreateHomeBody pins the POST /api/homes body contract (PR-G7). No body
// keeps the legacy behavior (unnamed home, generated key) for the demo seed and
// older clients. A present name or key is passed through to the service, but a
// present-and-blank name or key is a 400 that never reaches the service, and
// the service's validation sentinels map to 400. A malformed body is a 400.
func TestCreateHomeBody(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		createErr  error
		wantStatus int
		wantCalled bool
		wantName   string
		wantKey    models.HouseKey
		wantError  string
	}{
		{name: "no body creates an unnamed home with a generated key", body: "", wantStatus: http.StatusCreated, wantCalled: true},
		{name: "empty object behaves like no body", body: `{}`, wantStatus: http.StatusCreated, wantCalled: true},
		{name: "null fields behave like absent ones", body: `{"name":null,"key":null}`, wantStatus: http.StatusCreated, wantCalled: true},
		{name: "name and key are passed through", body: `{"name":"The Addams","key":"13a4-b82f"}`, wantStatus: http.StatusCreated, wantCalled: true, wantName: "The Addams", wantKey: "13a4-b82f"},
		{name: "name without key generates a key", body: `{"name":"The Addams"}`, wantStatus: http.StatusCreated, wantCalled: true, wantName: "The Addams"},
		{name: "blank name is rejected", body: `{"name":"   "}`, wantStatus: http.StatusBadRequest, wantError: msgInvalidHomeName},
		{name: "empty key is rejected", body: `{"name":"The Addams","key":""}`, wantStatus: http.StatusBadRequest, wantError: msgInvalidHouseKey},
		{name: "service name rejection is 400", body: `{"name":"x"}`, createErr: services.ErrInvalidHomeName, wantStatus: http.StatusBadRequest, wantCalled: true, wantName: "x", wantError: msgInvalidHomeName},
		{name: "service key rejection is 400", body: `{"key":"ZZZZZZZZ"}`, createErr: services.ErrInvalidHouseKey, wantStatus: http.StatusBadRequest, wantCalled: true, wantKey: "ZZZZZZZZ", wantError: msgInvalidHouseKey},
		{name: "malformed body is 400", body: `{"name":`, wantStatus: http.StatusBadRequest, wantError: "invalid request body"},
		{name: "throttled create is 429", body: "", createErr: services.ErrThrottled, wantStatus: http.StatusTooManyRequests, wantCalled: true, wantError: "too many attempts, slow down"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := &stubAuth{token: "minted-token", home: 12345}
			h := &stubHome{
				created:   services.CreatedHome{Number: 12345, Name: tt.wantName, Key: "13A4B82F"},
				createErr: tt.createErr,
			}
			srv := newTestServer(auth, h)

			req := httptest.NewRequest(http.MethodPost, "/api/homes", strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if called := h.createCalls > 0; called != tt.wantCalled {
				t.Fatalf("service called = %v, want %v", called, tt.wantCalled)
			}
			if tt.wantCalled && (h.createName != tt.wantName || h.createKey != tt.wantKey) {
				t.Fatalf("CreateHome(name=%q, key=%q), want (%q, %q)", h.createName, h.createKey, tt.wantName, tt.wantKey)
			}
			// httptest.NewRequest uses RemoteAddr 192.0.2.1:1234; the
			// limiter key is the host without the port.
			if tt.wantCalled && h.createIP != "192.0.2.1" {
				t.Fatalf("CreateHome ip = %q, want %q", h.createIP, "192.0.2.1")
			}
			if tt.wantError != "" && !strings.Contains(rec.Body.String(), tt.wantError) {
				t.Fatalf("body %q does not contain %q", rec.Body.String(), tt.wantError)
			}
			if tt.wantStatus == http.StatusCreated {
				var body createHomeResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if body.HomeNumber != 12345 || body.Key != "13A4B82F" || body.HomeName != tt.wantName {
					t.Fatalf("response = %+v, want number 12345, key 13A4B82F, name %q", body, tt.wantName)
				}
			}
		})
	}
}

// TestIdentifyMemberRequiresSession asserts POST /api/members is a protected
// operation (task 25.1, Req 4.1, 18.5, PR-4): no cookie is 401, a body home
// different from the session home is 403, and neither writes a member. A
// matching or omitted body home identifies the member in the SESSION home.
// The rejection depends only on the cookie and the session home, never on
// whether the body's home exists, so the response leaks no existence signal.
func TestIdentifyMemberRequiresSession(t *testing.T) {
	const sessionHome = models.HomeNumber(10001)

	tests := []struct {
		name       string
		cookie     string
		body       string
		wantStatus int
		wantCalls  int
	}{
		{name: "no cookie, existing-looking home is 401", body: `{"homeNumber":10000,"name":"x"}`, wantStatus: http.StatusUnauthorized},
		{name: "no cookie, unknown home is 401", body: `{"homeNumber":99998,"name":"x"}`, wantStatus: http.StatusUnauthorized},
		{name: "invalid cookie is 401", cookie: "bogus", body: `{"homeNumber":10001,"name":"x"}`, wantStatus: http.StatusUnauthorized},
		{name: "other home in body is 403", cookie: "tok", body: `{"homeNumber":10000,"name":"x"}`, wantStatus: http.StatusForbidden},
		{name: "unknown home in body is 403", cookie: "tok", body: `{"homeNumber":99998,"name":"x"}`, wantStatus: http.StatusForbidden},
		{name: "same home in body is 200", cookie: "tok", body: `{"homeNumber":10001,"name":"Ann"}`, wantStatus: http.StatusOK, wantCalls: 1},
		{name: "omitted home uses session home", cookie: "tok", body: `{"name":"Ann"}`, wantStatus: http.StatusOK, wantCalls: 1},
	}

	bodies := map[int]string{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &stubHome{}
			srv := newTestServer(&stubAuth{token: "tok", home: sessionHome}, h)

			req := httptest.NewRequest(http.MethodPost, "/api/members", strings.NewReader(tt.body))
			if tt.cookie != "" {
				req.Header.Set("Cookie", cookieHeader(tt.cookie))
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if h.identifyCalls != tt.wantCalls {
				t.Fatalf("IdentifyMember calls = %d, want %d", h.identifyCalls, tt.wantCalls)
			}
			if tt.wantStatus != http.StatusOK {
				// Same status must mean the same body, whatever home was sent.
				if prev, ok := bodies[rec.Code]; ok && prev != rec.Body.String() {
					t.Fatalf("body %q differs from earlier %d body %q (existence leak)", rec.Body.String(), rec.Code, prev)
				}
				bodies[rec.Code] = rec.Body.String()
				return
			}
			if h.identifyHome != sessionHome {
				t.Fatalf("identified in home %d, want session home %d", h.identifyHome, sessionHome)
			}
			var got identifyMemberResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got.HomeNumber != int(sessionHome) || got.Name != "Ann" {
				t.Fatalf("response = %+v, want home %d name Ann", got, sessionHome)
			}
		})
	}
}
