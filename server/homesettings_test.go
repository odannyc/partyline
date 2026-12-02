package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// readFrameOfType reads frames on conn until one with the given type arrives
// (returning its raw JSON) or the deadline passes (fatal). Other frames, such
// as the connect-time CALL_STATE snapshot, are skipped.
func readFrameOfType(t *testing.T, conn *websocket.Conn, msgType string, within time.Duration) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("readFrameOfType(%s): %v", msgType, err)
		}
		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err == nil && env.Type == msgType {
			return data
		}
	}
}

// expectNoFrameOfType asserts no frame of msgType arrives within the window
// and that the connection stays open (a timeout, not a close, ends the read).
func expectNoFrameOfType(t *testing.T, conn *websocket.Conn, msgType string, within time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) != -1 {
				t.Fatalf("expectNoFrameOfType(%s): connection was closed: %v", msgType, err)
			}
			return
		}
		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err == nil && env.Type == msgType {
			t.Fatalf("expectNoFrameOfType: received an unexpected %s", msgType)
		}
	}
}

// homeSettingsRequest drives a home-settings route through the full handler
// (auth + home match + handler) with the given session cookie.
func homeSettingsRequest(srv *Server, method, target, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Cookie", cookieHeader(token))
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// TestRenameHomeRoute covers PATCH /api/homes/{home} (PR-H4): success returns
// the trimmed name and pushes HOME_UPDATED to that home's sockets only; a bad
// name is 400 with no push; the route is session-protected and home-matched.
func TestRenameHomeRoute(t *testing.T) {
	const ownerHome = models.HomeNumber(10081)
	const otherHome = models.HomeNumber(10082)
	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"owner-token": {Home: ownerHome, ExpiresAt: time.Now().Add(time.Hour)},
		"other-token": {Home: otherHome, ExpiresAt: time.Now().Add(time.Hour)},
	}}
	home := &stubHome{}
	srv := New(Deps{Home: home, Presence: newFakePresence(), Call: fakeCall{}, Auth: auth, AllowedWSOrigins: []string{"localhost:5173"}})
	ts := httptest.NewServer(http.HandlerFunc(srv.hub.ServeWS))
	defer ts.Close()

	ownerConn := dialHubWS(t, ts.URL, "owner-token", callerBrowserMemberID)
	defer func() { _ = ownerConn.Close(websocket.StatusNormalClosure, "") }()
	otherConn := dialHubWS(t, ts.URL, "other-token", answererMemberID)
	defer func() { _ = otherConn.Close(websocket.StatusNormalClosure, "") }()
	waitForConns(t, srv.hub, 2, 2*time.Second)

	rec := homeSettingsRequest(srv, http.MethodPatch, "/api/homes/10081", "owner-token", `{"name":"  The Smiths "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename status = %d, want 200 (body %s)", rec.Code, rec.Body)
	}
	var body renameHomeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.HomeNumber != int(ownerHome) || body.HomeName != "The Smiths" {
		t.Fatalf("rename body = %+v, want {10081 The Smiths}", body)
	}
	var msg homeUpdatedMessage
	if err := json.Unmarshal(readFrameOfType(t, ownerConn, msgTypeHomeUpdated, 3*time.Second), &msg); err != nil {
		t.Fatalf("decode HOME_UPDATED: %v", err)
	}
	if msg.HomeName != "The Smiths" {
		t.Fatalf("HOME_UPDATED homeName = %q, want %q", msg.HomeName, "The Smiths")
	}
	expectNoFrameOfType(t, otherConn, msgTypeHomeUpdated, 300*time.Millisecond)

	home.renameErr = services.ErrInvalidHomeName
	if rec := homeSettingsRequest(srv, http.MethodPatch, "/api/homes/10081", "owner-token", `{"name":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad name status = %d, want 400", rec.Code)
	}
	expectNoFrameOfType(t, ownerConn, msgTypeHomeUpdated, 300*time.Millisecond)

	if rec := homeSettingsRequest(srv, http.MethodPatch, "/api/homes/10081", "", `{"name":"x"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie status = %d, want 401", rec.Code)
	}
	if rec := homeSettingsRequest(srv, http.MethodPatch, "/api/homes/10081", "other-token", `{"name":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("other home status = %d, want 403", rec.Code)
	}
}

// TestRekeyHomeRouteStatus pins the rekey status mapping (PR-H4) and that the
// handler asks the service to keep the presenting session's token.
func TestRekeyHomeRouteStatus(t *testing.T) {
	const h = models.HomeNumber(10083)
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"success", nil, http.StatusNoContent},
		{"bad new key", services.ErrInvalidHouseKey, http.StatusBadRequest},
		{"wrong current key", services.ErrInvalidKey, http.StatusUnauthorized},
		{"throttled", services.ErrThrottled, http.StatusTooManyRequests},
		{"store failure", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := &stubHome{rekeyErr: tc.err}
			srv := newTestServer(&stubAuth{token: "tok", home: h}, home)
			rec := homeSettingsRequest(srv, http.MethodPost, "/api/homes/10083/rekey", "tok", `{"currentKey":"13A4B82F","newKey":"C0FFEE42"}`)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body)
			}
			if home.rekeyCalls != 1 || home.rekeyToken != "tok" {
				t.Fatalf("service calls = %d keep token = %q, want 1 and %q", home.rekeyCalls, home.rekeyToken, "tok")
			}
		})
	}

	srv := newTestServer(&stubAuth{token: "tok", home: h}, &stubHome{})
	if rec := homeSettingsRequest(srv, http.MethodPost, "/api/homes/10083/rekey", "", `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie status = %d, want 401", rec.Code)
	}
}

// TestRekeyRevokesOtherSessions asserts that after a successful rekey the hub
// sends SESSION_REVOKED {reason: rekeyed} to every socket of the home opened
// with another session and closes it, while the socket of the session that
// made the change and sockets of other homes stay open (PR-H4).
func TestRekeyRevokesOtherSessions(t *testing.T) {
	const h = models.HomeNumber(10084)
	const elsewhere = models.HomeNumber(10085)
	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"keeper":    {Home: h, ExpiresAt: time.Now().Add(time.Hour)},
		"housemate": {Home: h, ExpiresAt: time.Now().Add(time.Hour)},
		"neighbor":  {Home: elsewhere, ExpiresAt: time.Now().Add(time.Hour)},
	}}
	srv := New(Deps{Home: &stubHome{}, Presence: newFakePresence(), Call: fakeCall{}, Auth: auth, AllowedWSOrigins: []string{"localhost:5173"}})
	ts := httptest.NewServer(http.HandlerFunc(srv.hub.ServeWS))
	defer ts.Close()

	keeperConn := dialHubWS(t, ts.URL, "keeper", callerBrowserMemberID)
	defer func() { _ = keeperConn.Close(websocket.StatusNormalClosure, "") }()
	housemateConn := dialHubWS(t, ts.URL, "housemate", answererMemberID)
	defer func() { _ = housemateConn.Close(websocket.StatusNormalClosure, "") }()
	neighborConn := dialHubWS(t, ts.URL, "neighbor", answererMemberID)
	defer func() { _ = neighborConn.Close(websocket.StatusNormalClosure, "") }()
	waitForConns(t, srv.hub, 3, 2*time.Second)

	rec := homeSettingsRequest(srv, http.MethodPost, "/api/homes/10084/rekey", "keeper", `{"currentKey":"13A4B82F","newKey":"C0FFEE42"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("rekey status = %d, want 204 (body %s)", rec.Code, rec.Body)
	}

	var msg sessionRevokedMessage
	if err := json.Unmarshal(readFrameOfType(t, housemateConn, msgTypeSessionRevoked, 3*time.Second), &msg); err != nil {
		t.Fatalf("decode SESSION_REVOKED: %v", err)
	}
	if msg.Reason != "rekeyed" {
		t.Fatalf("SESSION_REVOKED reason = %q, want rekeyed", msg.Reason)
	}
	// The housemate's socket is then closed by the server.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, _, err := housemateConn.Read(ctx)
		if err == nil {
			continue
		}
		if got := websocket.CloseStatus(err); got != websocket.StatusPolicyViolation {
			t.Fatalf("housemate close status = %v (err %v), want StatusPolicyViolation", got, err)
		}
		break
	}

	// Only the keeper's connection is left registered for the home. (Checked
	// before the no-frame reads below: a timed-out client read closes the
	// client side of the socket.)
	deadline := time.Now().Add(2 * time.Second)
	for {
		srv.hub.mu.RLock()
		set := srv.hub.conns[h]
		remaining := len(set)
		keptOnly := true
		for _, c := range set {
			if !bytes.Equal(c.sessionHash, services.SessionTokenHash("keeper")) {
				keptOnly = false
			}
		}
		srv.hub.mu.RUnlock()
		if remaining == 1 && keptOnly {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("home %d has %d live connections after rekey (keeper only: %v), want just the keeper", h, remaining, keptOnly)
		}
		time.Sleep(10 * time.Millisecond)
	}

	expectNoFrameOfType(t, keeperConn, msgTypeSessionRevoked, 300*time.Millisecond)
	expectNoFrameOfType(t, neighborConn, msgTypeSessionRevoked, 300*time.Millisecond)
}
