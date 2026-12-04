//go:build docker

// This file is the high-level, coarse/black-box end-to-end integration suite
// for Party Line (task 12.3). It drives the system's PUBLIC surface ONLY — the
// HTTP API and the WebSocket hub reachable over the network — under
// `docker compose`, exactly as a browser would, and never imports an internal
// package (partyline/*, server/*). Every wire shape it needs is mirrored in
// helpers_test.go.
//
// It folds in and REPLACES the former two-browser end-to-end smoke test: the
// one-caller/one-answerer room lifecycle still lives in call_room_test.go (task
// 5.3, Req 9.1/9.2/9.3/9.5), and these journeys extend the same cookie-aware
// helpers to walk the rest of the public surface:
//
//	create home (key shown once) -> login (with rate limiting) -> identify
//	member -> phonebook CRUD (+ cross-home scoping) -> dial/ring/pickup/hangup
//	-> party-line join/drop -> busy -> ring-out -> voicemail upload ->
//	playback/delete.
//
// # Running
//
// These are LIVE-stack tests gated behind the `docker` build tag, so a plain
// `go test ./...` never runs (or fails) them. Bring the stack up and pass the
// tag:
//
//	make up
//	go test -tags docker ./integrationtests/...
//
// # Ring-out timing
//
// The ring-out journey waits for the server's ring timer to fire. That timeout
// is configurable (PARTYLINE_RING_TIMEOUT, default 20s) and is too long for a
// snappy test, so the suite expects a SHORTENED ring timeout in the test
// environment. Set it on the backend before `make up`, e.g.:
//
//	PARTYLINE_RING_TIMEOUT=3s docker compose up --build -d
//
// The journey still tolerates the real 20s default via a generous deadline
// (ringOutDeadline).
//
// # Voicemail (ring-out capture)
//
// The caller's browser records the message and uploads it with the voicemail
// token from MACHINE_ANSWERED (PR-F6); there is no server-side recording. The
// ring-out journey plays the browser's part over the public surface: it reads
// MACHINE_ANSWERED, fetches the greeting, and POSTs a small clip to the upload
// endpoint, so it needs nothing beyond the normal compose stack.
package integrationtests

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"
)

// ringOutDeadline bounds how long the ring-out journey waits for the server's
// ring timer to fire and route the unanswered call to the answering machine. It
// is generous enough to cover the 20s default (PARTYLINE_RING_TIMEOUT) plus
// slack; a shortened server timeout simply makes the wait resolve sooner.
const ringOutDeadline = 35 * time.Second

// TestFullFlowCreateLoginIdentify walks the front door of the public surface:
// a fresh home is created with its one-time key, that key logs the home in and
// a wrong key is rejected, and a member identity is established. Fresh throwaway
// homes keep this journey isolated from the seeded demo homes and from the
// other journeys.
//
// Covers the create-home (Req 1.x, 2.x), login (Req 3.x), and identify (Req
// 4.x) public surface.
func TestFullFlowCreateLoginIdentify(t *testing.T) {
	requireServer(t)

	// 1. Create home: the one-time key is returned exactly once (createHome
	//    asserts it is an 8-char alphanumeric key and the number is a random
	//    5-digit value >= 10000 — PR-2 made numbers random, not an identity
	//    column, and PR-3 made the key an 8-char alphanumeric string).
	home := createHome(t)

	// 2a. A WRONG key is rejected with 401 (invalid house key). wrongKey keeps
	//     it a well-formed 8-char alphanumeric key that differs from the real
	//     one so only the key mismatch is under test.
	wrong := newClient(t)
	status, raw := wrong.do(http.MethodPost, "/api/login", jsonBody(t, map[string]any{
		"homeNumber": home.HomeNumber,
		"key":        wrongKey(home.Key),
	}), "application/json")
	if status != http.StatusUnauthorized {
		t.Fatalf("login with wrong key status = %d, want 401 (body: %s)", status, raw)
	}

	// 2b. The CORRECT key logs the home in and issues a session cookie.
	//
	// Note on the unknown-home-number login path (PR-4): an unknown number on
	// LOGIN returns the SAME 401 invalid-key error as a wrong key (no
	// home-existence leak; no 404 "number not in service" on /api/login). That
	// is asserted directly in the server/service unit tests; the integration
	// suite does not probe a specific unknown number here because home numbers
	// are randomly allocated across the valid 10000..99999 range (PR-2), so any
	// fixed "unknown" number could collide with a throwaway home created by
	// another journey and flake. The wrong-key 401 above exercises the same
	// handler branch over the public surface.
	c := loginHome(t, home, "alex")

	// 3. Identify a member through the public API ("who are you?"). The id is
	//    echoed back; the WS member identity itself comes from the session's
	//    remembered name set at login, exercised by the call journeys.
	member := c.identify("alex")
	if member.HomeNumber != home.HomeNumber {
		t.Fatalf("identify home = %d, want %d", member.HomeNumber, home.HomeNumber)
	}

	// Identify is protected (task 25.1, PR-4): without a session cookie it is
	// 401 and no member is written.
	anon := newClient(t)
	status, raw = anon.do(http.MethodPost, "/api/members", jsonBody(t, map[string]any{
		"homeNumber": home.HomeNumber,
		"name":       "intruder",
	}), "application/json")
	if status != http.StatusUnauthorized {
		t.Fatalf("identify without a cookie status = %d, want 401 (body: %s)", status, raw)
	}

	// The logged-in session resolves to this home over whoami (the restore
	// path the frontend uses on reload). The session starts with no remembered
	// name (login did not carry one), so the name is empty until set.
	var who struct {
		HomeNumber int    `json:"homeNumber"`
		MemberName string `json:"memberName"`
	}
	c.doJSON(http.MethodGet, "/api/session", nil, http.StatusOK, &who)
	if who.HomeNumber != home.HomeNumber {
		t.Fatalf("whoami home = %d, want %d", who.HomeNumber, home.HomeNumber)
	}

	// Set the remembered name on this session (the member telling the server
	// who they are) and confirm whoami now restores it — the reload-without-
	// retyping path over the public surface.
	c.doJSON(http.MethodPut, "/api/session/name", map[string]any{"name": "alex"}, http.StatusNoContent, nil)
	var named struct {
		HomeNumber int    `json:"homeNumber"`
		MemberName string `json:"memberName"`
	}
	c.doJSON(http.MethodGet, "/api/session", nil, http.StatusOK, &named)
	if named.MemberName != "alex" {
		t.Fatalf("whoami remembered name after update = %q, want %q", named.MemberName, "alex")
	}

	// Leave Home (logout): the session is revoked and whoami now 401s.
	c.doJSON(http.MethodPost, "/api/logout", nil, http.StatusNoContent, nil)
	if s, b := c.do(http.MethodGet, "/api/session", nil, ""); s != http.StatusUnauthorized {
		t.Fatalf("whoami after logout status = %d, want 401 (body: %s)", s, b)
	}
}

// TestFullFlowCreateAutoLogin proves the create-home auto-login path over the
// PUBLIC surface (PR-1 / 15.3): creating a home sets the session cookie on the
// 201 response, so the creating client is ALREADY authenticated and can reach a
// protected route — whoami — WITHOUT a separate login. whoami resolves to the
// freshly-created home, and the session starts with no remembered name (create
// carries none), exactly like the frontend's create→logged-in transition.
//
// Covers the create-home auto-login flow (Req 1.x flow, 18.1).
func TestFullFlowCreateAutoLogin(t *testing.T) {
	requireServer(t)

	// Create a home and keep the creating client (it holds the auto-login
	// cookie); no explicit /api/login is performed.
	home, creator := createHomeAutoLogin(t)

	// whoami over the create cookie alone resolves to the new home with an
	// empty remembered name — the home is logged in straight from create.
	var who struct {
		HomeNumber int    `json:"homeNumber"`
		MemberName string `json:"memberName"`
	}
	creator.doJSON(http.MethodGet, "/api/session", nil, http.StatusOK, &who)
	if who.HomeNumber != home.HomeNumber {
		t.Fatalf("whoami after create (no login) home = %d, want %d", who.HomeNumber, home.HomeNumber)
	}
	if who.MemberName != "" {
		t.Fatalf("whoami after create remembered name = %q, want empty (create carries no name)", who.MemberName)
	}

	// The auto-login session also reaches a protected per-home route (the
	// creator's own phonebook) without a separate login — the cookie alone
	// satisfies auth and the home-match guard.
	var list []contactResult
	creator.doJSON(http.MethodGet, phonebookPath(home.HomeNumber), nil, http.StatusOK, &list)
	if len(list) != 0 {
		t.Fatalf("fresh home phonebook = %+v, want empty", list)
	}
}

// TestFullFlowLoginRateLimiting hammers wrong-key logins on a DEDICATED
// throwaway home until the per-IP limiter throttles with a 429. Using a fresh
// home means we never lock out the demo homes; the limiter is keyed on the
// CLIENT IP (PR-5), so this test pins every attempt to ONE dedicated synthetic
// client IP (via X-Forwarded-For) to drain a single bucket — without that, each
// client would present its own unique synthetic IP (see newClient) and the
// limiter would never engage. The dedicated IP also keeps the drain from
// starving any other journey's per-IP budget.
//
// Timing assumption: the limiter is a fixed window (a small per-IP budget
// over ~1 minute) and it is checked BEFORE key verification, so once throttled
// EVEN THE CORRECT KEY is refused until the window elapses. We therefore assert
// only that rapid wrong attempts reach a 429 (the throttle engaging), and do
// NOT assert an immediate post-throttle success — that would require waiting
// out the whole window and make the live test flaky. A dedicated throwaway home
// keeps the lockout harmless.
//
// Covers the login rate-limiting public surface (Req 3.3, 3.4, 3.5).
func TestFullFlowLoginRateLimiting(t *testing.T) {
	requireServer(t)

	home := createHome(t)
	bad := map[string]any{"homeNumber": home.HomeNumber, "key": wrongKey(home.Key)}

	// All attempts must share ONE client IP to drain a single per-IP bucket —
	// that is the whole point of the per-IP limiter (PR-5). Each client would
	// otherwise get its own synthetic IP (see newClient) and never throttle, so
	// we pin a single DEDICATED synthetic IP here. It is unique to this test so
	// draining it never starves another journey's bucket.
	const rateLimitIP = "198.51.255.254"

	// Hammer wrong-key logins. Each is either a 401 (bad key, under budget) or
	// a 429 (throttled, budget exhausted). We only need to observe the throttle
	// engaging; the budget is small, so a generous ceiling of attempts reaches
	// it quickly. We stop at the first 429.
	const maxAttempts = 25
	throttled := false
	for i := 0; i < maxAttempts; i++ {
		c := newClient(t)
		c.xff = rateLimitIP
		status, raw := c.do(http.MethodPost, "/api/login", jsonBody(t, bad), "application/json")
		switch status {
		case http.StatusTooManyRequests:
			throttled = true
		case http.StatusUnauthorized:
			// Still under budget; keep going.
		default:
			t.Fatalf("login attempt %d status = %d, want 401 or 429 (body: %s)", i+1, status, raw)
		}
		if throttled {
			break
		}
	}
	if !throttled {
		t.Fatalf("never observed a 429 after %d rapid wrong-key logins; the per-IP limiter did not throttle", maxAttempts)
	}
}

// TestFullFlowPhonebookCRUDAndScoping exercises the per-home phonebook over the
// public surface: add (valid + rejected invalid number), list, update, delete —
// all authenticated and scoped to the owning home — then proves scoping by
// showing another home's session (403) and an unauthenticated client (401)
// cannot reach this home's phonebook.
//
// Covers the phonebook public surface (Req 6.1–6.6) and the per-home session
// scoping that guards it (Req 18.5).
func TestFullFlowPhonebookCRUDAndScoping(t *testing.T) {
	requireServer(t)

	ownerHome := createHome(t)
	otherHome := createHome(t)
	owner := loginHome(t, ownerHome, "owner")
	other := loginHome(t, otherHome, "stranger")

	pbPath := phonebookPath(ownerHome.HomeNumber)

	// Add: a VALID contact (its number must be a real home number, so we point
	// it at the other throwaway home).
	var added contactResult
	owner.doJSON(http.MethodPost, pbPath, map[string]any{
		"name":   "Grandma",
		"number": otherHome.HomeNumber,
	}, http.StatusCreated, &added)
	if added.ID == "" || added.Number != otherHome.HomeNumber {
		t.Fatalf("added contact = %+v, want id set and number %d", added, otherHome.HomeNumber)
	}

	// Add: an INVALID number (below the 5-digit home-number floor) is rejected.
	status, raw := owner.do(http.MethodPost, pbPath, jsonBody(t, map[string]any{
		"name":   "Nope",
		"number": 42,
	}), "application/json")
	if status != http.StatusBadRequest {
		t.Fatalf("add invalid-number contact status = %d, want 400 (body: %s)", status, raw)
	}

	// List: the one valid contact is present; the rejected one never landed.
	var list []contactResult
	owner.doJSON(http.MethodGet, pbPath, nil, http.StatusOK, &list)
	if len(list) != 1 || list[0].ID != added.ID {
		t.Fatalf("phonebook list = %+v, want exactly the one added contact", list)
	}

	// Update: rename the contact in place.
	var updated contactResult
	owner.doJSON(http.MethodPut, pbPath+"/"+added.ID, map[string]any{
		"name":   "Grandma Rose",
		"number": otherHome.HomeNumber,
	}, http.StatusOK, &updated)
	if updated.Name != "Grandma Rose" {
		t.Fatalf("updated contact name = %q, want %q", updated.Name, "Grandma Rose")
	}

	// Cross-home scoping: the OTHER home's session cannot read this home's
	// phonebook (home-match middleware -> 403), and an UNAUTHENTICATED client
	// is refused outright (withAuth -> 401). Either proves the phonebook is
	// per-home and never a global directory.
	if s, b := other.do(http.MethodGet, pbPath, nil, ""); s != http.StatusForbidden {
		t.Fatalf("cross-home phonebook read status = %d, want 403 (body: %s)", s, b)
	}
	anon := newClient(t)
	if s, b := anon.do(http.MethodGet, pbPath, nil, ""); s != http.StatusUnauthorized {
		t.Fatalf("unauthenticated phonebook read status = %d, want 401 (body: %s)", s, b)
	}

	// Delete: remove the contact; the inbox is then empty.
	owner.doJSON(http.MethodDelete, pbPath+"/"+added.ID, nil, http.StatusNoContent, nil)
	var empty []contactResult
	owner.doJSON(http.MethodGet, pbPath, nil, http.StatusOK, &empty)
	if len(empty) != 0 {
		t.Fatalf("phonebook after delete = %+v, want empty", empty)
	}
}

// TestFullFlowPartyLineAndBusy drives the multi-party and single-line surface
// end-to-end over the WebSocket:
//
//   - Party line: the answering home has TWO present members (two browsers =
//     two sessions on one home). One answers a dial (Active, roster = answerer);
//     the second joins the Active call (party line: roster grows to two via
//     ON_THE_LINE and the line stays Active). One drops — the call stays Active
//     for the other (roster shrinks to one). The last out returns the line Idle.
//   - Busy: while that call is Active, a THIRD home dialing the answering home
//     gets a Busy CALL_STATE, and the existing call is left undisturbed.
//
// Covers the party-line (Req 10.1–10.6) and single-line/busy (Req 11.1–11.6)
// public surface.
func TestFullFlowPartyLineAndBusy(t *testing.T) {
	requireServer(t)

	// Caller + a two-member answering home + a third busy-prober home.
	callerHome := createHome(t)
	houseHome := createHome(t)
	thirdHome := createHome(t)

	caller := loginHome(t, callerHome, "caller")
	// Two browsers of the SAME home: two independent logins, each remembering a
	// different member name, so the home has two distinct present members.
	mom := loginHome(t, houseHome, "mom")
	dad := loginHome(t, houseHome, "dad")
	third := loginHome(t, thirdHome, "third")

	callerWS := caller.dialWS("caller")
	defer callerWS.close()
	momWS := mom.dialWS("mom")
	defer momWS.close()
	dadWS := dad.dialWS("dad")
	defer dadWS.close()

	// Dial the two-member house; both present members ring.
	callerWS.send(map[string]any{"type": "DIAL", "targetHome": houseHome.HomeNumber})
	momWS.waitFor("RING", nil, 5*time.Second)
	dadWS.waitFor("RING", nil, 5*time.Second)

	// Mom answers: the call goes Active on both ends.
	momWS.send(map[string]any{"type": "PICKUP"})
	momWS.waitForCallState("Active", 5*time.Second)
	callerWS.waitForCallState("Active", 5*time.Second)

	// Dad joins the Active call (party line). The roster grows to two and the
	// line NEVER leaves Active — a housemate joining is never classified Busy.
	dadWS.send(map[string]any{"type": "PICKUP"})
	waitForRosterSize(t, momWS, 2, 5*time.Second)

	// Busy: while the house line is Active, the third home dialing it gets a
	// Busy CALL_STATE. The existing call must be undisturbed — mom stays Active.
	thirdWS := third.dialWS("third")
	defer thirdWS.close()
	thirdWS.send(map[string]any{"type": "DIAL", "targetHome": houseHome.HomeNumber})
	thirdWS.waitForCallState("Busy", 5*time.Second)

	// The existing party-line call is still Active for its participants: mom
	// sees the roster still holding both members (the busy dial changed
	// nothing). We re-read by having dad drop and asserting the call survives.

	// Drop one participant (dad): the call stays Active for mom; the roster
	// shrinks back to one.
	dadWS.send(map[string]any{"type": "HANGUP"})
	waitForRosterSize(t, momWS, 1, 5*time.Second)

	// Last participant out (mom): the room tears down and the line returns Idle
	// on both ends.
	momWS.send(map[string]any{"type": "HANGUP"})
	momWS.waitForCallState("Idle", 5*time.Second)
	callerWS.waitForCallState("Idle", 5*time.Second)

	// The busy third caller hangs up and its own line returns Idle (Busy ->
	// Idle), confirming the busy signal left it in a recoverable state.
	thirdWS.send(map[string]any{"type": "HANGUP"})
	thirdWS.waitForCallState("Idle", 5*time.Second)
}

// TestFullFlowRingOutToAnsweringMachine drives the voicemail path end to end
// over the public surface, playing the caller browser's part (PR-F6):
//
//	record greeting (PUT) -> dial a home whose present member does NOT answer ->
//	the ring times out -> the caller's socket gets MACHINE_ANSWERED with a
//	voicemail token -> fetch the greeting with the token -> caller hangs up ->
//	POST the recorded clip with the token -> exactly ONE message lands in the
//	callee's inbox and the message-waiting indicator is set -> a replayed
//	upload is rejected -> play (marks played, indicator clears) -> delete.
//
// The voicemail requests are sent from a client with NO session cookie: the
// token is their only credential (the real caller is logged in to another
// home). The callee keeps one present member who never picks up, so the ring
// times out AND that member observes MESSAGE_WAITING over its WebSocket.
//
// See the file header on ring-out timing: set a SHORTENED PARTYLINE_RING_TIMEOUT
// on the backend for a snappy run.
//
// Covers the greeting (Req 13.x), ring-out (Req 14.x, PR-F6), and inbox /
// message-waiting (Req 15.x) public surface.
func TestFullFlowRingOutToAnsweringMachine(t *testing.T) {
	requireServer(t)

	callerHome := createHome(t)
	calleeHome := createHome(t)
	caller := loginHome(t, callerHome, "caller")
	callee := loginHome(t, calleeHome, "housemate")

	// Record the callee home's outgoing greeting (PUT greeting).
	const greetingBytes = "fake-webm-greeting-bytes"
	st, raw := callee.do(http.MethodPut, greetingPath(calleeHome.HomeNumber), strings.NewReader(greetingBytes), "audio/webm")
	if st != http.StatusCreated {
		t.Fatalf("save greeting status = %d, want 201 (body: %s)", st, raw)
	}

	// The callee keeps one present member connected (so the indicator push has
	// a recipient) who deliberately does NOT answer, so the ring times out.
	calleeWS := callee.dialWS("housemate")
	defer calleeWS.close()
	callerWS := caller.dialWS("caller")
	defer callerWS.close()

	// Dial the callee; its present member rings but never picks up.
	callerWS.send(map[string]any{"type": "DIAL", "targetHome": calleeHome.HomeNumber})
	calleeWS.waitFor("RING", nil, 5*time.Second)

	// The ring times out (this is where PARTYLINE_RING_TIMEOUT elapses, hence
	// the generous deadline): the dialing member's socket gets MACHINE_ANSWERED.
	var answered machineAnswered
	callerWS.waitFor("MACHINE_ANSWERED", &answered, ringOutDeadline)
	if answered.Token == "" {
		t.Fatalf("MACHINE_ANSWERED carried no token")
	}
	if answered.ToHome != calleeHome.HomeNumber || answered.MaxSeconds != 120 || !answered.HasGreeting {
		t.Fatalf("MACHINE_ANSWERED = %+v, want toHome=%d maxSeconds=120 hasGreeting=true", answered, calleeHome.HomeNumber)
	}
	// The callee's line is free again.
	calleeWS.waitForCallState("Idle", 5*time.Second)

	// The caller's browser fetches the greeting with the token alone.
	browser := newClient(t) // no session cookie
	st, raw = browser.do(http.MethodGet, voicemailPath(answered.Token, "greeting"), nil, "")
	if st != http.StatusOK || string(raw) != greetingBytes {
		t.Fatalf("GET voicemail greeting = %d %q, want 200 %q", st, raw, greetingBytes)
	}

	// The caller hangs up (recording stops) and its line returns to Idle; the
	// hangup itself writes no message.
	callerWS.send(map[string]any{"type": "HANGUP"})
	callerWS.waitForCallState("Idle", 5*time.Second)

	// The browser uploads the clip right after hanging up.
	clip := []byte("fake-webm-voicemail-message")
	st, raw = browser.do(http.MethodPost, voicemailPath(answered.Token, "message"), bytes.NewReader(clip), "audio/webm;codecs=opus")
	if st != http.StatusCreated {
		t.Fatalf("POST voicemail message = %d, want 201 (body: %s)", st, raw)
	}

	// The callee's present member sees the message-waiting light come on.
	var waiting messageWaiting
	calleeWS.waitFor("MESSAGE_WAITING", &waiting, 10*time.Second)
	if !waiting.Waiting {
		t.Fatalf("MESSAGE_WAITING after upload = false, want true")
	}

	// Exactly one unplayed message from the caller home landed in the inbox.
	var inbox []messageResult
	callee.doJSON(http.MethodGet, messagesPath(calleeHome.HomeNumber), nil, http.StatusOK, &inbox)
	if len(inbox) != 1 {
		t.Fatalf("inbox after voicemail has %d messages, want exactly 1", len(inbox))
	}
	msg := inbox[0]
	if msg.Played {
		t.Fatalf("new message is already played, want unplayed")
	}
	if msg.FromHome == nil || *msg.FromHome != callerHome.HomeNumber {
		t.Fatalf("message fromHome = %v, want %d", msg.FromHome, callerHome.HomeNumber)
	}

	// The token is single use: a replay is rejected and writes nothing.
	st, _ = browser.do(http.MethodPost, voicemailPath(answered.Token, "message"), bytes.NewReader(clip), "audio/webm")
	if st != http.StatusGone {
		t.Fatalf("replayed POST voicemail message = %d, want 410", st)
	}
	callee.doJSON(http.MethodGet, messagesPath(calleeHome.HomeNumber), nil, http.StatusOK, &inbox)
	if len(inbox) != 1 {
		t.Fatalf("inbox after replay has %d messages, want 1", len(inbox))
	}

	// Play the message: it streams back the uploaded clip, is marked played,
	// and (as the last unplayed message) the indicator clears.
	audioPath := messagesPath(calleeHome.HomeNumber) + "/" + msg.ID + "/audio"
	s, b := callee.do(http.MethodGet, audioPath, nil, "")
	if s != http.StatusOK {
		t.Fatalf("play message status = %d, want 200 (body: %s)", s, b)
	}
	if !bytes.Equal(b, clip) {
		t.Fatalf("played audio = %q, want the uploaded clip %q", b, clip)
	}
	var cleared messageWaiting
	calleeWS.waitFor("MESSAGE_WAITING", &cleared, 10*time.Second)
	if cleared.Waiting {
		t.Fatalf("MESSAGE_WAITING after playing the only message = true, want false (indicator should clear)")
	}

	// Delete the message: the inbox is empty.
	callee.doJSON(http.MethodDelete, messagesPath(calleeHome.HomeNumber)+"/"+msg.ID, nil, http.StatusNoContent, nil)
	var afterDelete []messageResult
	callee.doJSON(http.MethodGet, messagesPath(calleeHome.HomeNumber), nil, http.StatusOK, &afterDelete)
	if len(afterDelete) != 0 {
		t.Fatalf("inbox after delete has %d messages, want 0", len(afterDelete))
	}
}

// waitForRosterSize reads ON_THE_LINE frames on the given WebSocket until the
// roster reaches wantSize (or the deadline elapses). The party-line roster
// changes on every join/drop, so this tolerates intermediate sizes and other
// interleaved message types.
func waitForRosterSize(t *testing.T, ws *wsClient, wantSize int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("%s: timed out waiting for ON_THE_LINE roster size %d", ws.name, wantSize)
		}
		var roster onTheLine
		ws.waitFor("ON_THE_LINE", &roster, remaining)
		if len(roster.Members) == wantSize {
			return
		}
	}
}

// wrongKey returns a key guaranteed to differ from the real one while staying a
// well-formed 8-char alphanumeric key (the login path verifies against the
// stored hash; any mismatch is rejected). Flipping the first character to a
// different hex digit keeps it 8 chars and in the alphabet.
func wrongKey(real string) string {
	if len(real) == 0 {
		return "00000000"
	}
	first := "0"
	if real[0] == '0' {
		first = "1"
	}
	return first + real[1:]
}

// TestGreetingLoadAndReset covers PR-H1 over the public surface: a home on the
// default greeting reads 404; after a save the same bytes come back; DELETE
// returns it to the default (404), and a repeated DELETE is still 204.
func TestGreetingLoadAndReset(t *testing.T) {
	requireServer(t)

	h := createHome(t)
	member := loginHome(t, h, "reviewer")
	path := greetingPath(h.HomeNumber)

	if st, raw := member.do(http.MethodGet, path, nil, ""); st != http.StatusNotFound {
		t.Fatalf("GET greeting before any save = %d, want 404 (body: %s)", st, raw)
	}

	const greetingBytes = "fake-webm-greeting-for-review"
	if st, raw := member.do(http.MethodPut, path, strings.NewReader(greetingBytes), "audio/webm"); st != http.StatusCreated {
		t.Fatalf("save greeting status = %d, want 201 (body: %s)", st, raw)
	}
	if st, raw := member.do(http.MethodGet, path, nil, ""); st != http.StatusOK || string(raw) != greetingBytes {
		t.Fatalf("GET greeting after save = %d %q, want 200 %q", st, raw, greetingBytes)
	}

	for i := 0; i < 2; i++ {
		if st, raw := member.do(http.MethodDelete, path, nil, ""); st != http.StatusNoContent {
			t.Fatalf("DELETE greeting #%d = %d, want 204 (body: %s)", i+1, st, raw)
		}
	}
	if st, raw := member.do(http.MethodGet, path, nil, ""); st != http.StatusNotFound {
		t.Fatalf("GET greeting after reset = %d, want 404 (body: %s)", st, raw)
	}
}
