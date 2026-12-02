package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// fakePresence is a minimal PresenceService stand-in that records the home AND
// member identity it was asked to Join. It lets the hub tests assert whether
// the WebSocket upgrade actually reached handler code (Join is only invoked
// after Accept succeeds) and WHICH identity was used for the presence session
// (the ?member= id, not the session's remembered display name — PR-B1).
//
// rejectNonUUID, when set, makes Join fail for a member identity that is not a
// canonical UUID, mirroring the real Postgres session store (UpsertSession →
// parseUUID). This is what turns the PR-B1 regression into a hard failure: if
// the hub ever reverts to passing the remembered display name, Join errors and
// the upgrade closes instead of staying open.
type fakePresence struct {
	mu            sync.Mutex
	joinedHome    models.HomeNumber
	joinedMember  models.MemberID
	joined        bool
	joinErr       error
	rejectNonUUID bool
	joinCh        chan struct{}
}

func newFakePresence() *fakePresence {
	return &fakePresence{joinCh: make(chan struct{}, 1)}
}

func (f *fakePresence) Join(_ context.Context, home models.HomeNumber, member models.MemberID, _ services.ConnID) error {
	f.mu.Lock()
	f.joinedHome = home
	f.joinedMember = member
	f.joined = true
	if f.rejectNonUUID && !looksLikeUUID(string(member)) {
		f.joinErr = errNonUUIDIdentity
	}
	err := f.joinErr
	f.mu.Unlock()
	select {
	case f.joinCh <- struct{}{}:
	default:
	}
	return err
}

func (f *fakePresence) Heartbeat(context.Context, services.ConnID) error { return nil }
func (f *fakePresence) Leave(context.Context, services.ConnID) error     { return nil }
func (f *fakePresence) WhosHome(context.Context, models.HomeNumber) ([]models.Member, error) {
	return nil, nil
}

func (f *fakePresence) didJoin() (models.HomeNumber, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.joinedHome, f.joined
}

func (f *fakePresence) joinedIdentity() models.MemberID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.joinedMember
}

var errNonUUIDIdentity = errors.New("presence identity is not a canonical UUID")

// looksLikeUUID is a cheap canonical-hyphenated-UUID shape check (8-4-4-4-12
// hex). It stands in for the real store's parseUUID so the hub test can reject
// a freeform display name the way Postgres would, without a database.
func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}

// fakeAuth is a minimal AuthService stand-in for the hub tests. It resolves one
// known token to a fixed (home, memberName) and fails closed (ErrSessionInvalid)
// for anything else, so the WS tests can assert the upgrade is gated on a valid
// Home Session cookie.
type fakeAuth struct {
	token      string
	home       models.HomeNumber
	memberName string
}

func (f fakeAuth) IssueSession(context.Context, models.HomeNumber, string) (models.SessionToken, error) {
	return models.SessionToken{}, nil
}

func (f fakeAuth) ResolveSession(_ context.Context, token string) (models.AuthSession, error) {
	if token == "" || token != f.token {
		return models.AuthSession{}, services.ErrSessionInvalid
	}
	return models.AuthSession{Home: f.home, MemberName: f.memberName}, nil
}

func (f fakeAuth) UpdateSessionName(context.Context, string, string) error { return nil }
func (f fakeAuth) RevokeSession(context.Context, string) error             { return nil }

// fakeCall is a no-op CallService; the origin tests never drive call signaling.
// snapshot is the canned view returned by Snapshot (the zero value reads as an
// Idle line with nobody on it).
type fakeCall struct {
	snapshot services.CallView
}

func (fakeCall) Dial(context.Context, models.HomeNumber, models.MemberID, models.HomeNumber) (services.CallView, error) {
	return services.CallView{}, nil
}
func (fakeCall) Pickup(context.Context, models.HomeNumber, models.MemberID) (services.CallView, error) {
	return services.CallView{}, nil
}
func (fakeCall) Hangup(context.Context, models.HomeNumber, models.MemberID) (services.CallView, error) {
	return services.CallView{}, nil
}
func (fakeCall) OnRingTimeout(context.Context, models.HomeNumber) error { return nil }
func (fakeCall) LineState(context.Context, models.HomeNumber) (models.LineState, error) {
	return "", nil
}
func (fakeCall) MemberDisconnected(context.Context, models.HomeNumber, models.MemberID) error {
	return nil
}
func (f fakeCall) Snapshot(_ context.Context, home models.HomeNumber) (services.CallView, error) {
	v := f.snapshot
	v.Home = home
	return v, nil
}

// TestServeWSSendsCallSnapshotOnConnect pins PR-E6: right after a connection
// opens, the hub sends THAT connection the home's current CALL_STATE and
// ON_THE_LINE roster (from the call service), so a refreshed page reflects the
// backend's real line instead of assuming Idle.
func TestServeWSSendsCallSnapshotOnConnect(t *testing.T) {
	const home = models.HomeNumber(10046)

	call := fakeCall{snapshot: services.CallView{
		State: models.StateActive,
		OnTheLine: []models.Member{
			{ID: aliceMemberID, Home: home, Name: "Alice"},
		},
	}}
	auth := fakeAuth{token: "good-token", home: home, memberName: "alice"}
	hub := NewHub(newFakePresence(), call, auth, OriginPolicy{Allowed: []string{"localhost:5173"}}, testLiveKitPublicURL)

	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()

	conn := dialHubWS(t, ts.URL, "good-token", aliceMemberID)
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var gotState *callStateMessage
	var gotRoster *onTheLineMessage
	for gotState == nil || gotRoster == nil {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("reading snapshot: %v (state=%v roster=%v)", err, gotState, gotRoster)
		}
		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		switch env.Type {
		case msgTypeCallState:
			var m callStateMessage
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatalf("decode CALL_STATE: %v", err)
			}
			gotState = &m
		case msgTypeOnTheLine:
			if gotState == nil {
				t.Fatal("ON_THE_LINE arrived before CALL_STATE")
			}
			var m onTheLineMessage
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatalf("decode ON_THE_LINE: %v", err)
			}
			gotRoster = &m
		}
	}

	if gotState.State != string(models.StateActive) {
		t.Fatalf("snapshot CALL_STATE = %q, want %q", gotState.State, models.StateActive)
	}
	if len(gotRoster.Members) != 1 || gotRoster.Members[0].ID != aliceMemberID || gotRoster.Members[0].Name != "Alice" {
		t.Fatalf("snapshot ON_THE_LINE = %+v, want [Alice]", gotRoster.Members)
	}
}

// TestServeWSOriginAllowlist drives ServeWS through a real httptest server and a
// real websocket.Dial, asserting the origin allowlist is enforced on the
// handshake: an allowed Origin upgrades (101) and reaches Join, while a
// disallowed Origin is rejected before any handler code runs (no Join, non-101
// handshake). This is the regression guard for the nil-AcceptOptions bug that
// strict-same-origin 403'd every upgrade behind the proxy.
func TestServeWSOriginAllowlist(t *testing.T) {
	const home = models.HomeNumber(10023)

	tests := []struct {
		name        string
		origin      string
		privateLAN  bool // PARTYLINE_WS_ALLOW_PRIVATE_LAN
		wantUpgrade bool
	}{
		{
			name:        "configured explicit origin upgrades and joins",
			origin:      "http://localhost:5173",
			wantUpgrade: true,
		},
		{
			name:        "public URL host in the allowlist upgrades",
			origin:      "https://party-line.onrender.com",
			wantUpgrade: true,
		},
		{
			name:        "explicitly listed loopback IP origin upgrades with the flag off",
			origin:      "http://127.0.0.1:5173",
			wantUpgrade: true,
		},
		{
			// RFC1918 10.0.0.0/8 — a browser on another LAN computer.
			name:        "private-LAN origin (10/8) upgrades with the flag on",
			origin:      "http://10.1.2.3:5173",
			privateLAN:  true,
			wantUpgrade: true,
		},
		{
			// RFC1918 172.16.0.0/12.
			name:        "private-LAN origin (172.16/12) upgrades with the flag on",
			origin:      "http://172.16.5.5:5173",
			privateLAN:  true,
			wantUpgrade: true,
		},
		{
			// RFC1918 192.168.0.0/16 — the bug's exact reproduction origin.
			name:        "private-LAN origin (192.168/16) upgrades with the flag on",
			origin:      "http://192.168.1.55:5173",
			privateLAN:  true,
			wantUpgrade: true,
		},
		{
			name:        "private-LAN origin (192.168/16) is rejected with the flag off",
			origin:      "http://192.168.1.55:5173",
			privateLAN:  false,
			wantUpgrade: false,
		},
		{
			name:        "public origin is rejected",
			origin:      "http://evil.example.com",
			privateLAN:  true,
			wantUpgrade: false,
		},
		{
			// A public IP (not RFC1918/loopback) is NOT in the allowlist and
			// must be rejected like any other cross-site origin.
			name:        "public IP origin is rejected",
			origin:      "http://8.8.8.8:5173",
			privateLAN:  true,
			wantUpgrade: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			presence := newFakePresence()
			auth := fakeAuth{token: "good-token", home: home, memberName: "alice"}
			hub := NewHub(presence, fakeCall{}, auth, OriginPolicy{
				Allowed:         []string{"localhost:5173", "127.0.0.1:5173", "party-line.onrender.com"},
				AllowPrivateLAN: tt.privateLAN,
			}, testLiveKitPublicURL)

			ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
			defer ts.Close()

			// Build the ws:// URL; the HOME is authenticated from the session
			// cookie, so the query carries no home — only the canonical member
			// id the client sends as ?member= (the presence identity, PR-B1).
			wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?member=" + aliceMemberID

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
				HTTPHeader: http.Header{
					"Origin": {tt.origin},
					"Cookie": {sessionCookieName + "=good-token"},
				},
			})
			if resp != nil && resp.Body != nil {
				defer func() { _ = resp.Body.Close() }()
			}

			if tt.wantUpgrade {
				if err != nil {
					t.Fatalf("allowed origin: Dial failed: %v", err)
				}
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

				// Join runs asynchronously inside ServeWS after Accept returns;
				// wait briefly for it so we assert the handler actually ran.
				select {
				case <-presence.joinCh:
				case <-time.After(2 * time.Second):
					t.Fatal("allowed origin: upgrade succeeded but Join was never invoked")
				}
				gotHome, joined := presence.didJoin()
				if !joined {
					t.Fatal("allowed origin: expected Join to be invoked")
				}
				if gotHome != home {
					t.Fatalf("allowed origin: Join home = %d, want %d", gotHome, home)
				}
			} else {
				if err == nil {
					_ = conn.Close(websocket.StatusNormalClosure, "")
					t.Fatal("disallowed origin: expected handshake to fail, but Dial succeeded")
				}
				// A rejected handshake must be a non-101 response (the library
				// writes 403 for a disallowed origin).
				if resp != nil && resp.StatusCode == http.StatusSwitchingProtocols {
					t.Fatalf("disallowed origin: expected non-101, got %d", resp.StatusCode)
				}
				if resp != nil && resp.StatusCode != http.StatusForbidden {
					t.Logf("disallowed origin: handshake status = %d (expected 403)", resp.StatusCode)
				}
				// The handler must never have run.
				if _, joined := presence.didJoin(); joined {
					t.Fatal("disallowed origin: Join was invoked but the upgrade should have been rejected")
				}
			}
		})
	}
}

// aliceMemberID is a canonical UUID standing in for the member id the frontend
// resolves at the identify step and sends as ?member= on the WS upgrade. The
// session separately remembers a freeform DISPLAY NAME ("alice") — the two must
// not be conflated: the presence identity is this id, never the name (PR-B1).
const aliceMemberID = "11111111-1111-4111-8111-111111111111"

// TestServeWSUsesMemberIDNotRememberedName pins PR-B1: when the session carries
// a remembered display NAME (a non-UUID) but the WS is dialed with a canonical
// ?member=<uuid>, the presence Join MUST be invoked with the ?member= id, NOT
// the remembered name. The presence fake rejects non-UUID identities, mirroring
// the real Postgres store (UpsertSession -> parseUUID), so the old
// "prefer session remembered name" behavior would have failed the join and
// closed the socket — exactly the bug this guards against.
func TestServeWSUsesMemberIDNotRememberedName(t *testing.T) {
	const home = models.HomeNumber(10023)

	presence := newFakePresence()
	presence.rejectNonUUID = true // "alice" would be rejected; the UUID is accepted.
	// The session remembers the display name — the pre-PR-B1 code would have
	// used this as the presence identity and the join would have failed.
	auth := fakeAuth{token: "good-token", home: home, memberName: "alice"}
	hub := NewHub(presence, fakeCall{}, auth, OriginPolicy{Allowed: []string{"localhost:5173", "127.0.0.1:5173"}}, testLiveKitPublicURL)

	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?member=" + aliceMemberID

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": {"http://localhost:5173"},
			"Cookie": {sessionCookieName + "=good-token"},
		},
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	select {
	case <-presence.joinCh:
	case <-time.After(2 * time.Second):
		t.Fatal("upgrade succeeded but Join was never invoked")
	}

	if got := presence.joinedIdentity(); string(got) != aliceMemberID {
		t.Fatalf("Join identity = %q, want the ?member= id %q (remembered name must NOT be used)", got, aliceMemberID)
	}

	// The socket must still be alive: a DIAL frame placed on it reaches the
	// call service. If the join had failed (the old bug), the hub would have
	// closed the socket and the read below would error out.
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HEARTBEAT"}`)); err != nil {
		t.Fatalf("writing on the live socket failed (socket should stay open): %v", err)
	}
}

// TestServeWSRequiresMemberID asserts the upgrade is refused with 400 when the
// client sends no ?member= id. The member id is the presence identity and the
// client (the browser) always sends it; its absence is a client error, not an
// auth failure (the home still came from a valid cookie), so it is a 400, not a
// 401.
func TestServeWSRequiresMemberID(t *testing.T) {
	const home = models.HomeNumber(10023)

	presence := newFakePresence()
	auth := fakeAuth{token: "good-token", home: home, memberName: "alice"}
	hub := NewHub(presence, fakeCall{}, auth, OriginPolicy{Allowed: []string{"localhost:5173", "127.0.0.1:5173"}}, testLiveKitPublicURL)

	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()

	// No ?member= on the query.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": {"http://localhost:5173"},
			"Cookie": {sessionCookieName + "=good-token"},
		},
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected the upgrade to be refused for a missing member id, but Dial succeeded")
	}
	if resp == nil {
		t.Fatal("expected an HTTP response for the refused upgrade, got none")
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing member id: handshake status = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
	if _, joined := presence.didJoin(); joined {
		t.Fatal("missing member id: Join was invoked but the upgrade should have been refused")
	}
}

// multiHomeAuth resolves several session tokens, each to its own (home,
// memberName). It lets a single hub host connections for more than one home in
// a test (the caller home and the answerer home), which the single-home fakeAuth
// cannot express.
type multiHomeAuth struct {
	byToken map[string]models.AuthSession
}

func (m multiHomeAuth) IssueSession(context.Context, models.HomeNumber, string) (models.SessionToken, error) {
	return models.SessionToken{}, nil
}

func (m multiHomeAuth) ResolveSession(_ context.Context, token string) (models.AuthSession, error) {
	if sess, ok := m.byToken[token]; ok && token != "" {
		return sess, nil
	}
	return models.AuthSession{}, services.ErrSessionInvalid
}

func (m multiHomeAuth) UpdateSessionName(context.Context, string, string) error { return nil }
func (m multiHomeAuth) RevokeSession(context.Context, string) error             { return nil }

// dialHubWS opens a real WebSocket to the hub's ServeWS over an httptest server,
// authenticated by the given session token (the home is resolved from it) and
// carrying the member id as ?member= (the presence identity). It returns the
// live client connection; the caller closes it.
func dialHubWS(t *testing.T, serverURL, token, memberID string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws?member=" + memberID
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": {"http://localhost:5173"},
			"Cookie": {sessionCookieName + "=" + token},
		},
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		t.Fatalf("dialHubWS(member=%s): %v", memberID, err)
	}
	return conn
}

// testLiveKitPublicURL is the browser-facing LiveKit URL injected into every
// test hub; JOIN_ROOM assertions check the hub attaches exactly this value.
const testLiveKitPublicURL = "wss://partyline-test.livekit.cloud"

// readJoinRoom reads frames on conn until a JOIN_ROOM arrives (returning its
// room+token+url) or the deadline passes (fatal). It skips any other frames (e.g. a
// WHOS_HOME broadcast) so the assertion targets the admission specifically.
func readJoinRoom(t *testing.T, conn *websocket.Conn, within time.Duration) joinRoomMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("readJoinRoom: %v", err)
		}
		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.Type != msgTypeJoinRoom {
			continue
		}
		var msg joinRoomMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("readJoinRoom: decode JOIN_ROOM: %v", err)
		}
		return msg
	}
}

// expectNoJoinRoom asserts that NO JOIN_ROOM arrives on conn within the window
// (other frames are tolerated). It is how the test proves a member-scoped
// admission did not leak to the wrong connection.
func expectNoJoinRoom(t *testing.T, conn *websocket.Conn, within time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			// A read timeout/closure with no JOIN_ROOM seen is the success path.
			return
		}
		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.Type == msgTypeJoinRoom {
			t.Fatalf("expectNoJoinRoom: received an unexpected JOIN_ROOM (room=%s)", mustRoom(data))
		}
	}
}

func mustRoom(data []byte) string {
	var m joinRoomMessage
	_ = json.Unmarshal(data, &m)
	return m.Room
}

// callerAdminMemberID and answererMemberID are canonical UUIDs standing in for
// the presence identities (the ?member= ids) of a caller-home browser and an
// answerer-home browser.
const (
	callerBrowserMemberID = "22222222-2222-4222-8222-222222222222"
	answererMemberID      = "33333333-3333-4333-8333-333333333333"
)

// waitForJoins waits until the hub has registered n connections total across all
// homes, so Admit (which snapshots the connection set) sees the browsers. It
// polls the hub's registry under its lock rather than sleeping a fixed time.
func waitForConns(t *testing.T, hub *Hub, n int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		hub.mu.RLock()
		total := 0
		for _, set := range hub.conns {
			total += len(set)
		}
		hub.mu.RUnlock()
		if total >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("waitForConns: hub never registered %d connections within %s", n, within)
}

// TestAdmitCallerFansToCallerHome guards the FALLBACK caller-side JOIN_ROOM
// delivery (PR-B3, kept as the defensive path by PR-E5). It stands up a hub
// hosting two live connections — an answerer in the callee home and a browser
// in the caller home — and drives Admit the way the call service does on a
// pickup when no dialing member is remembered:
//
//   - the ANSWERER is admitted by its member id: the JOIN_ROOM reaches exactly
//     that one connection in the callee home, carrying the callee's room;
//   - the REMOTE CALLER is admitted under the synthetic
//     services.CallerParticipantIdentity(callerHome): because no connection
//     registers under that id, the hub fans the JOIN_ROOM to the caller home's
//     live connection(s) so the caller still joins the SAME (callee's) room.
//     The two ends receive the callee's room with DISTINCT tokens.
//
// The normal path (caller admitted by the dialing member id, delivered
// point-to-point) is covered by TestAdmitCallerByDialingMemberOnly.
func TestAdmitCallerFansToCallerHome(t *testing.T) {
	const callerHome = models.HomeNumber(10041)
	const calleeHome = models.HomeNumber(10042)

	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"caller-token": {Home: callerHome, MemberName: "caller"},
		"callee-token": {Home: calleeHome, MemberName: "answerer"},
	}}
	presence := newFakePresence()
	hub := NewHub(presence, fakeCall{}, auth, OriginPolicy{Allowed: []string{"localhost:5173", "127.0.0.1:5173"}}, testLiveKitPublicURL)

	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()

	callerConn := dialHubWS(t, ts.URL, "caller-token", callerBrowserMemberID)
	defer func() { _ = callerConn.Close(websocket.StatusNormalClosure, "") }()
	answererConn := dialHubWS(t, ts.URL, "callee-token", answererMemberID)
	defer func() { _ = answererConn.Close(websocket.StatusNormalClosure, "") }()

	// Both browsers must be registered before Admit snapshots the sets.
	waitForConns(t, hub, 2, 2*time.Second)

	const room = "home-10042"

	// Answerer admission: delivered point-to-point to the matching member id in
	// the callee home.
	hub.Admit(calleeHome, answererMemberID, room, "answerer-token")
	// Caller admission: the synthetic caller identity fans to the caller home.
	hub.Admit(callerHome, services.CallerParticipantIdentity(callerHome), room, "caller-join-token")

	answererJoin := readJoinRoom(t, answererConn, 3*time.Second)
	callerJoin := readJoinRoom(t, callerConn, 3*time.Second)

	if answererJoin.Room != room {
		t.Fatalf("answerer JOIN_ROOM room = %q, want %q", answererJoin.Room, room)
	}
	if callerJoin.Room != room {
		t.Fatalf("caller JOIN_ROOM room = %q, want %q (same room as answerer)", callerJoin.Room, room)
	}
	if answererJoin.Token == "" || callerJoin.Token == "" {
		t.Fatalf("a JOIN_ROOM carried an empty token (answerer=%q caller=%q)", answererJoin.Token, callerJoin.Token)
	}
	if answererJoin.Token == callerJoin.Token {
		t.Fatalf("answerer and caller got the same token %q, want distinct per-participant tokens", answererJoin.Token)
	}
	// PR-F4: both the member admission and the synthetic-caller fallback carry
	// the injected browser-facing LiveKit URL.
	if answererJoin.URL != testLiveKitPublicURL {
		t.Fatalf("answerer JOIN_ROOM url = %q, want %q", answererJoin.URL, testLiveKitPublicURL)
	}
	if callerJoin.URL != testLiveKitPublicURL {
		t.Fatalf("fallback caller JOIN_ROOM url = %q, want %q", callerJoin.URL, testLiveKitPublicURL)
	}
}

// TestAdmitMemberDoesNotLeakToOtherConnection pins that a member-scoped
// admission (an answerer / party-line joiner, addressed by member id) is
// delivered ONLY to the one matching connection and never to another browser in
// the same home. This guards the point-to-point property the scoped token
// depends on — it must not regress into a home-wide fan-out for member
// admissions now that caller admissions DO fan out.
func TestAdmitMemberDoesNotLeakToOtherConnection(t *testing.T) {
	const home = models.HomeNumber(10043)

	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"home-token": {Home: home, MemberName: "house"},
	}}
	presence := newFakePresence()
	hub := NewHub(presence, fakeCall{}, auth, OriginPolicy{Allowed: []string{"localhost:5173", "127.0.0.1:5173"}}, testLiveKitPublicURL)

	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()

	// Two housemates present in the SAME home (a party-line scenario). They
	// authenticate with the same home token but distinct member ids.
	const memberA = "44444444-4444-4444-8444-444444444444"
	const memberB = "55555555-5555-4555-8555-555555555555"
	connA := dialHubWS(t, ts.URL, "home-token", memberA)
	defer func() { _ = connA.Close(websocket.StatusNormalClosure, "") }()
	connB := dialHubWS(t, ts.URL, "home-token", memberB)
	defer func() { _ = connB.Close(websocket.StatusNormalClosure, "") }()

	waitForConns(t, hub, 2, 2*time.Second)

	// Admit only member A by id.
	hub.Admit(home, memberA, "home-10043", "a-token")

	// A receives the JOIN_ROOM; B must NOT (its token would be a leak).
	joinA := readJoinRoom(t, connA, 3*time.Second)
	if joinA.Token != "a-token" {
		t.Fatalf("member A JOIN_ROOM token = %q, want %q", joinA.Token, "a-token")
	}
	if joinA.URL != testLiveKitPublicURL {
		t.Fatalf("member A JOIN_ROOM url = %q, want %q", joinA.URL, testLiveKitPublicURL)
	}
	expectNoJoinRoom(t, connB, 500*time.Millisecond)
}

// TestAdmitCallerByDialingMemberOnly is the PR-E5 regression guard: with TWO
// live connections in the caller home (the dialing member and a housemate in
// another tab/browser), the caller admission addressed by the DIALING MEMBER's
// id reaches only that member's connection. The housemate receives no
// JOIN_ROOM, so two browsers never join LiveKit under one identity (which made
// LiveKit kick one as a duplicate). The answerer in the callee home still gets
// its own JOIN_ROOM for the same room with a distinct token.
func TestAdmitCallerByDialingMemberOnly(t *testing.T) {
	const callerHome = models.HomeNumber(10044)
	const calleeHome = models.HomeNumber(10045)
	const dialingMember = callerBrowserMemberID
	const housemate = "66666666-6666-4666-8666-666666666666"

	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"caller-token": {Home: callerHome, MemberName: "caller"},
		"callee-token": {Home: calleeHome, MemberName: "answerer"},
	}}
	presence := newFakePresence()
	hub := NewHub(presence, fakeCall{}, auth, OriginPolicy{Allowed: []string{"localhost:5173", "127.0.0.1:5173"}}, testLiveKitPublicURL)

	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()

	dialerConn := dialHubWS(t, ts.URL, "caller-token", dialingMember)
	defer func() { _ = dialerConn.Close(websocket.StatusNormalClosure, "") }()
	housemateConn := dialHubWS(t, ts.URL, "caller-token", housemate)
	defer func() { _ = housemateConn.Close(websocket.StatusNormalClosure, "") }()
	answererConn := dialHubWS(t, ts.URL, "callee-token", answererMemberID)
	defer func() { _ = answererConn.Close(websocket.StatusNormalClosure, "") }()

	waitForConns(t, hub, 3, 2*time.Second)

	const room = "home-10045"
	hub.Admit(calleeHome, answererMemberID, room, "answerer-token")
	hub.Admit(callerHome, dialingMember, room, "caller-join-token")

	answererJoin := readJoinRoom(t, answererConn, 3*time.Second)
	dialerJoin := readJoinRoom(t, dialerConn, 3*time.Second)

	if dialerJoin.Room != room || answererJoin.Room != room {
		t.Fatalf("JOIN_ROOM rooms = (caller %q, answerer %q), want both %q", dialerJoin.Room, answererJoin.Room, room)
	}
	if dialerJoin.Token != "caller-join-token" {
		t.Fatalf("dialing member JOIN_ROOM token = %q, want %q", dialerJoin.Token, "caller-join-token")
	}
	if dialerJoin.Token == answererJoin.Token {
		t.Fatalf("answerer and caller got the same token %q, want distinct per-participant tokens", dialerJoin.Token)
	}
	if dialerJoin.URL != testLiveKitPublicURL || answererJoin.URL != testLiveKitPublicURL {
		t.Fatalf("JOIN_ROOM urls = (caller %q, answerer %q), want both %q", dialerJoin.URL, answererJoin.URL, testLiveKitPublicURL)
	}
	// The housemate in the caller home must NOT receive the caller JOIN_ROOM.
	expectNoJoinRoom(t, housemateConn, 500*time.Millisecond)
}

// TestOriginAllowed unit-tests the origin gate in isolation (no server), pinning
// the policy: empty origin allowed; private-LAN/loopback IPs allowed on any
// port ONLY when the private-LAN flag is on; explicit allowlist hosts
// (including the public URL host) allowed; everything else rejected.
func TestOriginAllowed(t *testing.T) {
	allowed := []string{"localhost:5173", "localhost", "app.example.com:5173", "party-line.onrender.com"}

	tests := []struct {
		name       string
		origin     string
		privateLAN bool
		want       bool
	}{
		{name: "empty origin (same-origin / non-browser) allowed", origin: "", want: true},

		// Loopback, flag on.
		{name: "loopback IPv4 allowed (flag on)", origin: "http://127.0.0.1:5173", privateLAN: true, want: true},
		{name: "loopback IPv4 any port allowed (flag on)", origin: "http://127.0.0.1:9999", privateLAN: true, want: true},
		{name: "loopback IPv6 allowed (flag on)", origin: "http://[::1]:5173", privateLAN: true, want: true},

		// RFC1918 private ranges on any port, flag on.
		{name: "private 10/8 allowed (flag on)", origin: "http://10.1.2.3:5173", privateLAN: true, want: true},
		{name: "private 172.16/12 allowed (flag on)", origin: "http://172.16.5.5:5173", privateLAN: true, want: true},
		{name: "private 172.31/12 allowed (flag on)", origin: "http://172.31.0.1:8080", privateLAN: true, want: true},
		{name: "private 192.168/16 allowed (flag on)", origin: "https://192.168.1.55:5173", privateLAN: true, want: true},
		{name: "private no port allowed (flag on)", origin: "http://192.168.0.10", privateLAN: true, want: true},

		// The same private/loopback IPs with the flag off are rejected.
		{name: "loopback IPv4 rejected (flag off)", origin: "http://127.0.0.1:5173", want: false},
		{name: "loopback IPv6 rejected (flag off)", origin: "http://[::1]:5173", want: false},
		{name: "private 10/8 rejected (flag off)", origin: "http://10.1.2.3:5173", want: false},
		{name: "private 192.168/16 rejected (flag off)", origin: "http://192.168.1.55:5173", want: false},

		// Explicit allowlist (named hosts), regardless of the flag.
		{name: "configured host:port allowed", origin: "http://localhost:5173", want: true},
		{name: "configured bare host any port allowed", origin: "http://localhost:9999", want: true},
		{name: "configured named host allowed", origin: "http://app.example.com:5173", want: true},
		{name: "public URL host allowed", origin: "https://party-line.onrender.com", want: true},
		{name: "public URL host case-insensitive", origin: "https://Party-Line.onrender.com", want: true},

		// Rejected: public origins and public IPs not in the allowlist.
		{name: "public host rejected", origin: "http://evil.example.com", privateLAN: true, want: false},
		{name: "lookalike of public host rejected", origin: "https://party-line.onrender.com.evil.com", want: false},
		{name: "public IP rejected", origin: "http://8.8.8.8:5173", privateLAN: true, want: false},
		{name: "public 172.32 (outside 172.16/12) rejected", origin: "http://172.32.0.1:5173", privateLAN: true, want: false},
		{name: "named host not in allowlist rejected", origin: "http://app.example.com:6000", want: false},
		{name: "malformed origin rejected", origin: "://nope", privateLAN: true, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := OriginPolicy{Allowed: allowed, AllowPrivateLAN: tt.privateLAN}
			if got := originAllowed(tt.origin, policy); got != tt.want {
				t.Fatalf("originAllowed(%q, privateLAN=%v) = %v, want %v", tt.origin, tt.privateLAN, got, tt.want)
			}
		})
	}
}

// TestRingMessageCallerID pins the RING wire shape for caller ID (PR-G7): a
// named caller home carries fromName, an unnamed one omits it so the UI shows
// the number alone.
func TestRingMessageCallerID(t *testing.T) {
	tests := []struct {
		name     string
		fromName string
		want     string
	}{
		{name: "named caller carries fromName", fromName: "The Addams", want: `{"type":"RING","fromHome":10001,"fromName":"The Addams"}`},
		{name: "unnamed caller omits fromName", fromName: "", want: `{"type":"RING","fromHome":10001}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(newRingMessage(models.HomeNumber(10001), tt.fromName))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("RING = %s, want %s", got, tt.want)
			}
		})
	}
}
