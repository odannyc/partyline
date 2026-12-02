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
