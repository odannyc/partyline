//go:build docker

// Shared black-box helpers for the LIVE-stack integration suite (the
// `docker`-tagged tests). They drive the PUBLIC surface ONLY — the HTTP API and
// the WebSocket hub reachable over the network — and never import any internal
// package (partyline/*, server/*). Every wire shape is mirrored locally so the
// suite depends on the published contract, not the server's Go types, exactly
// as a real browser client would.
//
// # Sessions and the per-home client
//
// Since task 9.2 the server authenticates from a SESSION COOKIE, not the old
// `?home=&member=` query params:
//
//   - POST /api/login sets an httpOnly `partyline_session` cookie (and accepts
//     an optional `name` so the issued session REMEMBERS the member name).
//   - The protected HTTP routes (phonebook, greeting, messages) require that
//     cookie AND enforce that the session's home equals the {home} path segment.
//   - The WebSocket upgrade authenticates the HOME from the cookie and takes
//     WHO within the home from the canonical Member id the client sends as
//     `?member=<id>` (the presence identity; PR-B1). The session's remembered
//     display name is convenience data for restore/UI only and is NOT the
//     presence key — the rosters still show names because WHOS_HOME/ON_THE_LINE
//     project the name from the store by id.
//
// So the helpers thread the cookie through everything. Each logged-in home gets
// its own *client: an http.Client with its own cookie jar (so the Set-Cookie
// from /api/login is captured and replayed on later protected requests) plus
// the captured session token (replayed as a Cookie header on the ws upgrade,
// because the jar keys cookies by http(s):// origin and would not match a
// ws:// request). The helper runs the identify step to obtain the canonical
// member id and passes it as `?member=` on the upgrade — exactly as the browser
// does.
//
// Because sessions are per-home and the home-match middleware enforces the
// {home} path equals the session's home, each home MUST carry its own jar; a
// shared jar would let one home's cookie leak onto another home's requests.
package integrationtests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// sessionCookieName mirrors the server's httpOnly session cookie name. It is
// redeclared here (not imported) so the suite stays black-box; it must match
// server.sessionCookieName.
const sessionCookieName = "partyline_session"

// --- public wire shapes (mirrored locally so we stay black-box) --------------
//
// These structs mirror the server's JSON wire format. They are redeclared here
// rather than imported so the test depends on the published contract, not the
// server package — a real client only ever sees the wire bytes.

// createHomeResult mirrors POST /api/homes: the new home number and the
// one-time plaintext key (returned exactly once, "write this down").
type createHomeResult struct {
	HomeNumber int    `json:"homeNumber"`
	Key        string `json:"key"`
}

// identifyResult mirrors POST /api/members: the established member identity.
type identifyResult struct {
	ID         string `json:"id"`
	HomeNumber int    `json:"homeNumber"`
	Name       string `json:"name"`
}

// contactResult mirrors a single phonebook contact on the wire.
type contactResult struct {
	ID         string `json:"id"`
	HomeNumber int    `json:"homeNumber"`
	Name       string `json:"name"`
	Number     int    `json:"number"`
}

// messageResult mirrors a single answering-machine inbox message on the wire.
type messageResult struct {
	ID         string `json:"id"`
	HomeNumber int    `json:"homeNumber"`
	FromHome   *int   `json:"fromHome"`
	Played     bool   `json:"played"`
	CreatedAt  string `json:"createdAt"`
}

// wsEnvelope is the common "type" discriminator every server message carries.
type wsEnvelope struct {
	Type string `json:"type"`
}

// joinRoom mirrors the JOIN_ROOM payload: the LiveKit room name, the scoped
// per-participant access token minted for exactly that room + identity, and
// the browser-facing LiveKit URL (PARTYLINE_LIVEKIT_PUBLIC_URL, PR-F4).
type joinRoom struct {
	Type  string `json:"type"`
	Room  string `json:"room"`
	Token string `json:"token"`
	URL   string `json:"url"`
}

// callState mirrors the CALL_STATE payload pushed on every line transition.
type callState struct {
	Type  string `json:"type"`
	State string `json:"state"`
}

// messageWaiting mirrors the MESSAGE_WAITING payload pushed when the inbox's
// unplayed-message count crosses zero.
type messageWaiting struct {
	Type    string `json:"type"`
	Waiting bool   `json:"waiting"`
}

// machineAnswered mirrors the MACHINE_ANSWERED payload sent to the dialing
// member when a ring times out to the answering machine (PR-F6): the
// single-use voicemail token, the callee home, the maximum message length, and
// whether the callee recorded a greeting.
type machineAnswered struct {
	Type        string `json:"type"`
	Token       string `json:"token"`
	ToHome      int    `json:"toHome"`
	MaxSeconds  int    `json:"maxSeconds"`
	HasGreeting bool   `json:"hasGreeting"`
}

// onTheLine mirrors the ON_THE_LINE payload: the current "who's on the line"
// roster for a home.
type onTheLine struct {
	Type    string `json:"type"`
	Members []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"members"`
}

// --- the per-home authenticated client ---------------------------------------

// client is one logged-in home's view of the public surface: an http.Client
// with its OWN cookie jar (capturing the login Set-Cookie and replaying it on
// protected routes) plus the captured session token (replayed on the ws
// upgrade). Every home gets its own client so one home's session can never leak
// onto another's requests.
type client struct {
	t    *testing.T
	http *http.Client
	home int
	// xff is the X-Forwarded-For value this client presents on every request.
	// The login rate limiter is keyed PER CLIENT IP (PR-5 / 15.4) and the
	// stack under test trusts X-Forwarded-For for that IP
	// (PARTYLINE_CLIENT_IP_HEADER=X-Forwarded-For, see docs/development.md),
	// so giving each
	// logical client a UNIQUE synthetic IP mirrors real browsers behind a proxy
	// (distinct source IPs) and keeps one journey's login attempts from draining
	// another journey's per-IP budget. The rate-limiting journey deliberately
	// overrides this with a single shared IP to drain one bucket on purpose.
	xff string
	// token is the plaintext session token captured from the login cookie. It
	// is replayed as a Cookie header on the WebSocket upgrade because the jar
	// keys cookies by http(s):// origin and would not match a ws:// request.
	token string
	// memberID is the member's canonical id from the identify step. The
	// WebSocket hub takes WHO within the authenticated home from the ?member=
	// query param (PR-B1): the presence store keys its session row on the
	// member id, so WHO is that canonical id, never a freeform display name. We
	// identify to obtain it and pass it as ?member= on the upgrade, exactly as
	// the browser does.
	memberID string
	// memberName is the freeform display name for this client's member; it is
	// the identity the identify step resolves to memberID.
	memberName string
}

// clientIPSeq hands out a unique synthetic client IP per newClient call so each
// logical client lands in its own per-IP login rate-limit bucket (PR-5). It is
// atomic because journeys may build clients concurrently (parallel subtests).
var clientIPSeq atomic.Uint32

// syntheticClientIP renders a distinct, well-formed synthetic IPv4 for the n-th
// client. It encodes n across the lower two octets of the TEST-NET-2
// documentation range (198.51.100.0/16-ish usage here is synthetic and never
// routed), giving 65k distinct addresses — far more than any suite run needs —
// so no two clients ever share a per-IP rate-limit bucket within the window.
func syntheticClientIP(n uint32) string {
	return "198.51." + strconv.Itoa(int((n>>8)&0xff)) + "." + strconv.Itoa(int(n&0xff))
}

// newClient builds an unauthenticated per-home client with a fresh cookie jar
// and a UNIQUE synthetic client IP (presented as X-Forwarded-For) so its login
// attempts never drain another client's per-IP rate-limit budget. A cookie jar
// never errors for a nil options arg, so the construction is infallible in
// practice; we still fail the test defensively.
func newClient(t *testing.T) *client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("new cookie jar: %v", err)
	}
	return &client{
		t:    t,
		http: &http.Client{Jar: jar, Timeout: 10 * time.Second},
		xff:  syntheticClientIP(clientIPSeq.Add(1)),
	}
}

// doJSON issues an HTTP request with an optional JSON body against the public
// base URL, decoding a JSON response into out (when non-nil). It fails the test
// on any transport error or an unexpected status. The client's jar carries the
// session cookie automatically on protected routes.
func (c *client) doJSON(method, path string, body any, wantStatus int, out any) {
	c.t.Helper()
	status, raw := c.do(method, path, jsonBody(c.t, body), "application/json")
	if status != wantStatus {
		c.t.Fatalf("%s %s status = %d, want %d (body: %s)", method, path, status, wantStatus, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("decode %s %s body: %v (body: %s)", method, path, err, raw)
		}
	}
}

// do issues a raw HTTP request and returns the status code and raw body. It is
// the low-level primitive doJSON and the greeting/audio helpers build on; it
// fails the test only on a transport error, returning the status so callers can
// assert error codes (401/403/404/429) themselves.
func (c *client) do(method, path string, body io.Reader, contentType string) (int, []byte) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, baseURL()+path, body)
	if err != nil {
		c.t.Fatalf("build %s %s: %v", method, path, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	// Present this client's synthetic source IP so the per-IP login rate
	// limiter (PR-5) buckets each logical client separately; the stack under
	// test is started with PARTYLINE_CLIENT_IP_HEADER=X-Forwarded-For.
	if c.xff != "" {
		req.Header.Set("X-Forwarded-For", c.xff)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("read %s %s body: %v", method, path, err)
	}
	// Capture the session cookie on any response that sets it (login) so it can
	// be replayed on the ws upgrade.
	for _, ck := range resp.Cookies() {
		if ck.Name == sessionCookieName && ck.Value != "" {
			c.token = ck.Value
		}
	}
	return resp.StatusCode, raw
}

// login authenticates this client's home with its one-time key and then
// establishes the member identity (the "who are you?" step) to obtain the
// canonical member id. The Set-Cookie is captured by the jar (and token field)
// for later protected requests and the ws upgrade; the member id is captured
// for the ?member= query on the upgrade.
//
// We do NOT send the name in the login body: the presence identity on the WS
// upgrade is the canonical member id passed as ?member= (PR-B1), so the session
// need not remember a display name for calling to work. (Since PR-B1 the member
// id on the upgrade is authoritative for presence regardless of whether the
// session also remembers a name, so remembering one would be harmless here too;
// we simply keep the login body minimal.) Leaving the session name empty and
// passing the identified member id on the upgrade mirrors the frontend's
// contract.
func (c *client) login(home createHomeResult, memberName string) {
	c.t.Helper()
	c.home = home.HomeNumber
	c.memberName = memberName
	c.doJSON(http.MethodPost, "/api/login", map[string]any{
		"homeNumber": home.HomeNumber,
		"key":        home.Key,
	}, http.StatusOK, nil)
	if c.token == "" {
		c.t.Fatalf("login(home %d) did not set a session cookie", home.HomeNumber)
	}
	// Establish the member identity to obtain the canonical member id the
	// WebSocket upgrade needs.
	member := c.identify(memberName)
	c.memberID = member.ID
}

// --- top-level public-API helpers (unauthenticated) --------------------------

// createHome creates a fresh throwaway home through the public API and returns
// it. Fresh homes keep each journey isolated from the seeded demo homes
// (10000/10001) and from each other.
//
// Since PR-1 (15.3) creating a home AUTO-LOGS-IN: POST /api/homes sets the
// session cookie on the 201 response. This helper discards the creating client
// (and therefore that cookie) on purpose — the login-based journeys call
// loginHome afterward to get a cookie-carrying client, and that redundant
// second login still succeeds (it just issues another independent session). The
// auto-login-on-create path itself is exercised directly by
// createHomeAutoLogin / TestFullFlowCreateAutoLogin.
func createHome(t *testing.T) createHomeResult {
	t.Helper()
	res, _ := createHomeAutoLogin(t)
	return res
}

// createHomeAutoLogin creates a fresh throwaway home and returns BOTH the result
// AND the creating client, which is ALREADY authenticated: the 201 response from
// POST /api/homes set the session cookie (PR-1 / 15.3 auto-login), captured by
// this client's cookie jar and token field exactly like login does. The
// returned client can hit protected routes and whoami WITHOUT a separate login,
// proving create-home logs the creator straight in.
func createHomeAutoLogin(t *testing.T) (createHomeResult, *client) {
	t.Helper()
	c := newClient(t)
	var res createHomeResult
	c.doJSON(http.MethodPost, "/api/homes", nil, http.StatusCreated, &res)
	if res.HomeNumber < 10000 {
		t.Fatalf("created home number = %d, want >= 10000", res.HomeNumber)
	}
	if len(res.Key) != 8 {
		t.Fatalf("created home key = %q, want an 8-char alphanumeric key", res.Key)
	}
	// Auto-login contract: the create response must have set the session cookie,
	// so the creating client already holds a usable session token.
	if c.token == "" {
		t.Fatalf("create home %d did not set a session cookie (no auto-login)", res.HomeNumber)
	}
	c.home = res.HomeNumber
	return res, c
}

// loginHome creates an authenticated per-home client logged in as memberName.
// It is the common "create a client and log it in" shortcut used across the
// journeys.
func loginHome(t *testing.T, home createHomeResult, memberName string) *client {
	t.Helper()
	c := newClient(t)
	c.login(home, memberName)
	return c
}

// identify establishes a member identity (the "who are you?" step) through the
// public API and returns it. POST /api/members is protected (task 25.1), so it
// goes out on this logged-in client's session cookie and the member is created
// in the session's home; the returned id is what the WebSocket upgrade sends.
func (c *client) identify(name string) identifyResult {
	c.t.Helper()
	var res identifyResult
	c.doJSON(http.MethodPost, "/api/members", map[string]any{
		"homeNumber": c.home,
		"name":       name,
	}, http.StatusOK, &res)
	if res.ID == "" {
		c.t.Fatalf("identify(%d, %q) returned empty member id", c.home, name)
	}
	return res
}

// jsonBody marshals v to a JSON reader (nil → no body). It fails the test on a
// marshal error.
func jsonBody(t *testing.T, v any) io.Reader {
	t.Helper()
	if v == nil {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return bytes.NewReader(data)
}

// --- WebSocket client helper -------------------------------------------------

// wsClient is a thin test client over one member's live WebSocket. It drives
// the same intents a browser sends (DIAL / PICKUP / HANGUP) and reads the
// server's pushed events (RING / CALL_STATE / JOIN_ROOM / ON_THE_LINE /
// MESSAGE_WAITING) with a deadline so a missing message fails fast rather than
// hanging the suite.
type wsClient struct {
	t    *testing.T
	conn *websocket.Conn
	name string
}

// dialWS opens the client's authenticated WebSocket at /ws?member=<id>. The
// session cookie authenticates the HOME and is replayed as a Cookie header on
// the upgrade (the jar keys cookies by http(s):// origin, so it would not match
// a ws:// request). The member id — obtained at login via the identify step —
// is passed as the ?member= query so the hub uses that canonical id as the
// presence identity (PR-B1) — exactly as the browser does. The id on the
// upgrade is authoritative for presence; the session's display name, if any, is
// never the presence key.
func (c *client) dialWS(label string) *wsClient {
	c.t.Helper()
	if c.token == "" {
		c.t.Fatalf("dialWS(%s): client is not logged in (no session token)", label)
	}
	if c.memberID == "" {
		c.t.Fatalf("dialWS(%s): client has no identified member id", label)
	}
	u, err := url.Parse(baseURL())
	if err != nil {
		c.t.Fatalf("parse base url: %v", err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	u.Path = "/ws"
	u.RawQuery = url.Values{"member": {c.memberID}}.Encode()

	// The dial context bounds only the HTTP upgrade handshake. It must NOT be
	// cancelled while the connection is still in use: coder/websocket ties the
	// connection's lifetime to the request it was dialed with, so cancelling
	// here would tear the socket down the instant dialWS returns. We give the
	// handshake a short deadline and let it lapse naturally once connected.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	header := http.Header{}
	header.Set("Cookie", sessionCookieName+"="+c.token)
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPHeader: header,
	})
	// The handshake response body carries nothing useful on a successful
	// upgrade (the connection takes over the TCP stream), but close it to
	// release the reader — coder/websocket leaves ownership to the caller.
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		cancel()
		c.t.Fatalf("ws dial %s (%s): %v", u.String(), label, err)
	}
	// Release the handshake context's resources without cancelling the live
	// connection: a successful dial has finished the handshake, so the timer is
	// no longer needed, but each read/write below carries its own context.
	c.t.Cleanup(cancel)
	// Generous read buffer ceiling; messages here are tiny JSON envelopes.
	conn.SetReadLimit(1 << 20)
	return &wsClient{t: c.t, conn: conn, name: label}
}

// send writes a JSON intent frame.
func (c *wsClient) send(v any) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("%s: marshal send: %v", c.name, err)
	}
	if err := c.conn.Write(ctx, websocket.MessageText, data); err != nil {
		c.t.Fatalf("%s: ws write: %v", c.name, err)
	}
}

// close tears the socket down at the end of a test.
func (c *wsClient) close() {
	_ = c.conn.Close(websocket.StatusNormalClosure, "")
}

// readRaw reads one text frame with a deadline, returning the raw bytes.
func (c *wsClient) readRaw(timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, data, err := c.conn.Read(ctx)
	return data, err
}

// waitFor reads messages until one of the given type arrives (decoding it into
// out) or the deadline elapses. Other message types (e.g. a WHOS_HOME that
// races ahead) are skipped so the test is robust to interleaving. It fails the
// test if the wanted type never arrives.
func (c *wsClient) waitFor(wantType string, out any, timeout time.Duration) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			c.t.Fatalf("%s: timed out waiting for %s", c.name, wantType)
		}
		data, err := c.readRaw(remaining)
		if err != nil {
			c.t.Fatalf("%s: read while waiting for %s: %v", c.name, wantType, err)
		}
		var env wsEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.Type != wantType {
			continue
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				c.t.Fatalf("%s: decode %s: %v", c.name, wantType, err)
			}
		}
		return
	}
}

// tryWaitFor is the non-fatal sibling of waitFor: it reads messages until one
// of the given type arrives (decoding it into out) and returns true, or returns
// false when the deadline elapses or the read errors — WITHOUT failing the
// test. Callers use it when the absence of a message is a tolerable outcome
// they want to branch on.
func (c *wsClient) tryWaitFor(wantType string, out any, timeout time.Duration) bool {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		data, err := c.readRaw(remaining)
		if err != nil {
			return false
		}
		var env wsEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.Type != wantType {
			continue
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				return false
			}
		}
		return true
	}
}

// waitForCallState reads CALL_STATE frames until the line reaches wantState (or
// the deadline elapses). Intermediate states and other message types are
// skipped so the assertion tolerates the real transition sequence.
func (c *wsClient) waitForCallState(wantState string, timeout time.Duration) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			c.t.Fatalf("%s: timed out waiting for CALL_STATE %q", c.name, wantState)
		}
		data, err := c.readRaw(remaining)
		if err != nil {
			c.t.Fatalf("%s: read while waiting for CALL_STATE %q: %v", c.name, wantState, err)
		}
		var env wsEnvelope
		if err := json.Unmarshal(data, &env); err != nil || env.Type != "CALL_STATE" {
			continue
		}
		var cs callState
		if err := json.Unmarshal(data, &cs); err != nil {
			continue
		}
		if cs.State == wantState {
			return
		}
	}
}

// phonebookPath builds the per-home phonebook collection path for a home.
func phonebookPath(home int) string {
	return "/api/homes/" + strconv.Itoa(home) + "/phonebook"
}

// messagesPath builds the per-home answering-machine inbox collection path.
func messagesPath(home int) string {
	return "/api/homes/" + strconv.Itoa(home) + "/messages"
}

// greetingPath builds the per-home greeting upload path.
func greetingPath(home int) string {
	return "/api/homes/" + strconv.Itoa(home) + "/greeting"
}

// voicemailPath builds a token-authenticated voicemail path (PR-F6); op is
// "greeting" (GET) or "message" (POST).
func voicemailPath(token, op string) string {
	return "/api/voicemail/" + token + "/" + op
}

// fakeAudioClip returns a tiny but non-empty fake clip. The server validates
// the Content-Type and non-emptiness, not the actual audio decoding, so a short
// byte string is enough to exercise the greeting save/replace path over the
// public surface.
func fakeAudioClip() io.Reader {
	return strings.NewReader("fake-webm-audio-clip-bytes")
}
