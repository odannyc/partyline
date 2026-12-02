package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// Tests for loading and resetting a home's greeting (PR-H1 / D-PR-H1). The
// routes run against the real machine service over the in-memory stores from
// voicemail_test.go, with a session for vmCallee.

const greetingSessionToken = "callee-token"

// newGreetingServer is a voicemailServer whose Auth resolves
// greetingSessionToken to vmCallee, so the protected home routes are reachable.
func newGreetingServer(t *testing.T) *voicemailServer {
	t.Helper()
	vs := newVoicemailServer(t)
	srv := New(Deps{
		Presence:         newFakePresence(),
		Call:             fakeCall{},
		Machine:          vs.machine,
		Auth:             fakeAuth{token: greetingSessionToken, home: vmCallee},
		AllowedWSOrigins: []string{"localhost"},
	})
	vs.handler = srv.Handler()
	return vs
}

func (vs *voicemailServer) homeGreeting(method string, home models.HomeNumber, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/homes/"+strconv.Itoa(int(home))+"/greeting", nil)
	if token != "" {
		req.Header.Set("Cookie", cookieHeader(token))
	}
	rec := httptest.NewRecorder()
	vs.handler.ServeHTTP(rec, req)
	return rec
}

// TestGetHomeGreeting: a saved greeting streams with its stored type, the
// recorded time as Last-Modified, and no-store; a home on the default greeting
// is 404.
func TestGetHomeGreeting(t *testing.T) {
	t.Run("custom greeting", func(t *testing.T) {
		vs := newGreetingServer(t)
		vs.greeting(t, "hello", "audio/ogg;codecs=opus")

		rec := vs.homeGreeting(http.MethodGet, vmCallee, greetingSessionToken)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET greeting = %d, want 200 (%s)", rec.Code, rec.Body)
		}
		if got := rec.Body.String(); got != "hello" {
			t.Fatalf("body = %q, want %q", got, "hello")
		}
		h := rec.Header()
		if ct := h.Get("Content-Type"); ct != "audio/ogg" {
			t.Fatalf("Content-Type = %q, want audio/ogg", ct)
		}
		if cc := h.Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		lm, err := http.ParseTime(h.Get("Last-Modified"))
		if err != nil || !lm.Equal(vmGreetingRecordedAt) {
			t.Fatalf("Last-Modified = %q (%v), want %s", h.Get("Last-Modified"), err, vmGreetingRecordedAt.Format(time.RFC3339))
		}
	})

	t.Run("default greeting is 404", func(t *testing.T) {
		vs := newGreetingServer(t)
		if rec := vs.homeGreeting(http.MethodGet, vmCallee, greetingSessionToken); rec.Code != http.StatusNotFound {
			t.Fatalf("GET greeting with none saved = %d, want 404", rec.Code)
		}
	})
}

// TestDeleteHomeGreeting: DELETE removes the row and the file (204), callers
// then get the default prompt (voicemail greeting 404), and a repeat DELETE is
// still 204.
func TestDeleteHomeGreeting(t *testing.T) {
	vs := newGreetingServer(t)
	vs.greeting(t, "hello", "audio/webm")
	if vs.storage.saved() != 1 {
		t.Fatalf("setup: %d stored files, want 1", vs.storage.saved())
	}

	for i := 0; i < 2; i++ {
		if rec := vs.homeGreeting(http.MethodDelete, vmCallee, greetingSessionToken); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE greeting #%d = %d, want 204 (%s)", i+1, rec.Code, rec.Body)
		}
	}
	if vs.storage.saved() != 0 {
		t.Fatalf("%d stored files after DELETE, want 0", vs.storage.saved())
	}
	if rec := vs.homeGreeting(http.MethodGet, vmCallee, greetingSessionToken); rec.Code != http.StatusNotFound {
		t.Fatalf("GET greeting after DELETE = %d, want 404", rec.Code)
	}
	offer, err := vs.machine.StartVoicemail(context.Background(), vmCallee, vmCaller, "m-caller")
	if err != nil {
		t.Fatalf("StartVoicemail: %v", err)
	}
	if rec := vs.getGreeting(offer.Token); rec.Code != http.StatusNotFound {
		t.Fatalf("voicemail greeting after DELETE = %d, want 404 (default prompt)", rec.Code)
	}
}

// TestHomeGreetingRoutesProtected: GET and DELETE need a session (401) for the
// same home as the path (403), like the other /api/homes/{home} routes. A
// rejected DELETE leaves the greeting in place.
func TestHomeGreetingRoutesProtected(t *testing.T) {
	tests := []struct {
		name  string
		home  models.HomeNumber
		token string
		want  int
	}{
		{name: "no session", home: vmCallee, token: "", want: http.StatusUnauthorized},
		{name: "unknown session", home: vmCallee, token: "bogus", want: http.StatusUnauthorized},
		{name: "another home", home: vmCaller, token: greetingSessionToken, want: http.StatusForbidden},
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		for _, tt := range tests {
			t.Run(method+" "+tt.name, func(t *testing.T) {
				vs := newGreetingServer(t)
				vs.greeting(t, "hello", "audio/webm")
				if rec := vs.homeGreeting(method, tt.home, tt.token); rec.Code != tt.want {
					t.Fatalf("%s greeting = %d, want %d", method, rec.Code, tt.want)
				}
				if vs.storage.saved() != 1 {
					t.Fatalf("greeting file removed by a rejected request")
				}
			})
		}
	}
}

// The in-memory storage used here must satisfy the storage port.
var _ services.GreetingStorage = (*vmStorage)(nil)
