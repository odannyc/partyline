package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
	"github.com/odannyc/partyline/partyline/store"
)

// Tests for the voicemail endpoints and the MACHINE_ANSWERED push (PR-F6 /
// D-PR-F6). The endpoints run against the real machine service over small
// in-memory stores, so status codes are checked against real token behavior.

// vmGreetingStore is an in-memory store.GreetingStore (one greeting per home).
type vmGreetingStore struct {
	mu sync.Mutex
	g  map[models.HomeNumber]models.Greeting
}

func (s *vmGreetingStore) SaveGreeting(_ context.Context, g models.Greeting) (models.Greeting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g.ID = "greeting-" + strconv.Itoa(int(g.Home))
	g.CreatedAt = vmGreetingRecordedAt
	s.g[g.Home] = g
	return g, nil
}

func (s *vmGreetingStore) DeleteGreeting(_ context.Context, home models.HomeNumber) (models.Greeting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.g[home]
	if !ok {
		return models.Greeting{}, store.ErrNotFound
	}
	delete(s.g, home)
	return g, nil
}

// vmGreetingRecordedAt is the created_at the fake store stamps on a saved
// greeting (the real store uses now()).
var vmGreetingRecordedAt = time.Date(2025, 10, 31, 22, 15, 0, 0, time.UTC)

func (s *vmGreetingStore) GetGreeting(_ context.Context, home models.HomeNumber) (models.Greeting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.g[home]
	if !ok {
		return models.Greeting{}, store.ErrNotFound
	}
	return g, nil
}

// vmMessageStore is an in-memory store.MessageStore scoped by home.
type vmMessageStore struct {
	mu   sync.Mutex
	next int
	m    map[models.HomeNumber][]models.Message
}

func (s *vmMessageStore) AddMessage(_ context.Context, m models.Message) (models.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	m.ID = "message-" + strconv.Itoa(s.next)
	s.m[m.Home] = append(s.m[m.Home], m)
	return m, nil
}

func (s *vmMessageStore) ListMessages(_ context.Context, home models.HomeNumber) ([]models.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]models.Message(nil), s.m[home]...), nil
}

func (s *vmMessageStore) GetMessage(context.Context, models.HomeNumber, string) (models.Message, error) {
	return models.Message{}, store.ErrNotFound
}

func (s *vmMessageStore) MarkPlayed(context.Context, models.HomeNumber, string) (models.Message, error) {
	return models.Message{}, store.ErrNotFound
}

func (s *vmMessageStore) DeleteMessage(context.Context, models.HomeNumber, string) error {
	return store.ErrNotFound
}

func (s *vmMessageStore) CountUnplayed(_ context.Context, home models.HomeNumber) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.m[home] {
		if !m.Played {
			n++
		}
	}
	return n, nil
}

func (s *vmMessageStore) count(home models.HomeNumber) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m[home])
}

// vmStorage is an in-memory services.GreetingStorage.
type vmStorage struct {
	mu    sync.Mutex
	next  int
	files map[string][]byte
}

func (s *vmStorage) Save(_ context.Context, home models.HomeNumber, _ string, audio io.Reader) (string, error) {
	data, err := io.ReadAll(audio)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	path := strconv.Itoa(int(home)) + "/" + strconv.Itoa(s.next)
	s.files[path] = data
	return path, nil
}

func (s *vmStorage) Open(_ context.Context, path string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.files[path]
	if !ok {
		return nil, store.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *vmStorage) Remove(_ context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, path)
	return nil
}

func (s *vmStorage) saved() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.files)
}

const (
	vmCaller = models.HomeNumber(10001)
	vmCallee = models.HomeNumber(10002)
)

// voicemailServer is a Server whose Machine is the real machine service. Its
// Auth rejects every session, so a route that answers anything but 401 is
// reachable without a session cookie.
type voicemailServer struct {
	handler  http.Handler
	machine  services.MachineService
	messages *vmMessageStore
	storage  *vmStorage

	cmu   sync.Mutex
	clock time.Time
}

func newVoicemailServer(t *testing.T) *voicemailServer {
	t.Helper()
	vs := &voicemailServer{
		messages: &vmMessageStore{m: map[models.HomeNumber][]models.Message{}},
		storage:  &vmStorage{files: map[string][]byte{}},
		clock:    time.Date(2025, 10, 31, 23, 0, 0, 0, time.UTC),
	}
	greetings := &vmGreetingStore{g: map[models.HomeNumber]models.Greeting{}}
	vs.machine = services.NewMachineService(greetings, vs.messages, vs.storage, services.WithMachineClock(vs.now))
	srv := New(Deps{
		Presence:         newFakePresence(),
		Call:             fakeCall{},
		Machine:          vs.machine,
		Auth:             multiHomeAuth{},
		AllowedWSOrigins: []string{"localhost"},
	})
	vs.handler = srv.Handler()
	return vs
}

func (vs *voicemailServer) now() time.Time {
	vs.cmu.Lock()
	defer vs.cmu.Unlock()
	return vs.clock
}

func (vs *voicemailServer) advance(d time.Duration) {
	vs.cmu.Lock()
	defer vs.cmu.Unlock()
	vs.clock = vs.clock.Add(d)
}

func (vs *voicemailServer) greeting(t *testing.T, body, contentType string) {
	t.Helper()
	if _, err := vs.machine.SaveGreeting(context.Background(), vmCallee, contentType, strings.NewReader(body)); err != nil {
		t.Fatalf("SaveGreeting: %v", err)
	}
}

func (vs *voicemailServer) mint(t *testing.T) string {
	t.Helper()
	offer, err := vs.machine.StartVoicemail(context.Background(), vmCallee, vmCaller, "m-caller")
	if err != nil {
		t.Fatalf("StartVoicemail: %v", err)
	}
	return offer.Token
}

func (vs *voicemailServer) getGreeting(token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/voicemail/"+token+"/greeting", nil)
	rec := httptest.NewRecorder()
	vs.handler.ServeHTTP(rec, req)
	return rec
}

func (vs *voicemailServer) postMessage(token, contentType string, body io.Reader, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/voicemail/"+token+"/message", body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	vs.handler.ServeHTTP(rec, req)
	return rec
}

// TestVoicemailGreetingEndpoint: the greeting streams with its content type
// and does not spend the token; a home without a greeting is 404; an unknown
// token 404, an expired token 410. No session cookie is sent on any request.
func TestVoicemailGreetingEndpoint(t *testing.T) {
	t.Run("streams greeting without consuming the token", func(t *testing.T) {
		vs := newVoicemailServer(t)
		vs.greeting(t, "hello", "audio/ogg;codecs=opus")
		token := vs.mint(t)
		for i := 0; i < 2; i++ {
			rec := vs.getGreeting(token)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET greeting #%d = %d, want 200 (%s)", i+1, rec.Code, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "audio/ogg" {
				t.Fatalf("Content-Type = %q, want audio/ogg", ct)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
			}
			if rec.Body.String() != "hello" {
				t.Fatalf("body = %q, want hello", rec.Body)
			}
		}
		// The token still uploads after two greeting downloads.
		if rec := vs.postMessage(token, "audio/webm", strings.NewReader("msg"), nil); rec.Code != http.StatusCreated {
			t.Fatalf("POST after greeting = %d, want 201 (%s)", rec.Code, rec.Body)
		}
	})
	t.Run("no greeting is 404", func(t *testing.T) {
		vs := newVoicemailServer(t)
		if rec := vs.getGreeting(vs.mint(t)); rec.Code != http.StatusNotFound {
			t.Fatalf("GET greeting = %d, want 404", rec.Code)
		}
	})
	t.Run("unknown token is 404", func(t *testing.T) {
		vs := newVoicemailServer(t)
		vs.greeting(t, "hello", "audio/webm")
		for _, token := range []string{"nope", strings.Repeat("a", maxVoicemailTokenLen+1)} {
			if rec := vs.getGreeting(token); rec.Code != http.StatusNotFound {
				t.Fatalf("GET greeting(%d-char token) = %d, want 404", len(token), rec.Code)
			}
		}
	})
	t.Run("expired token is 410", func(t *testing.T) {
		vs := newVoicemailServer(t)
		vs.greeting(t, "hello", "audio/webm")
		token := vs.mint(t)
		vs.advance(services.VoicemailTokenTTL)
		if rec := vs.getGreeting(token); rec.Code != http.StatusGone {
			t.Fatalf("GET greeting = %d, want 410", rec.Code)
		}
	})
	t.Run("used token is 410", func(t *testing.T) {
		vs := newVoicemailServer(t)
		vs.greeting(t, "hello", "audio/webm")
		token := vs.mint(t)
		if rec := vs.postMessage(token, "audio/webm", strings.NewReader("msg"), nil); rec.Code != http.StatusCreated {
			t.Fatalf("POST = %d, want 201", rec.Code)
		}
		if rec := vs.getGreeting(token); rec.Code != http.StatusGone {
			t.Fatalf("GET greeting = %d, want 410", rec.Code)
		}
	})
}

// unsizedReader hides the concrete reader type so httptest leaves the request
// without a Content-Length (as a chunked upload would arrive).
type unsizedReader struct{ r io.Reader }

func (u unsizedReader) Read(p []byte) (int, error) { return u.r.Read(p) }

// TestVoicemailMessageEndpoint covers the upload contract: 201 with one inbox
// message for the callee, then 410 on replay; 404 unknown; 410 expired; 415
// wrong type; 400 empty or bad duration header; 413 too large or too long.
// Every rejection writes nothing.
func TestVoicemailMessageEndpoint(t *testing.T) {
	t.Run("happy path then replay", func(t *testing.T) {
		vs := newVoicemailServer(t)
		token := vs.mint(t)
		rec := vs.postMessage(token, "audio/webm;codecs=opus", strings.NewReader("the-message"),
			map[string]string{voicemailDurationHeader: "42.5"})
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST = %d, want 201 (%s)", rec.Code, rec.Body)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["status"] != "saved" {
			t.Fatalf("body = %s, want {\"status\":\"saved\"}", rec.Body)
		}
		msgs, _ := vs.messages.ListMessages(context.Background(), vmCallee)
		if len(msgs) != 1 || msgs[0].FromHome == nil || *msgs[0].FromHome != vmCaller || msgs[0].Played {
			t.Fatalf("callee inbox = %+v, want one unplayed message from %d", msgs, vmCaller)
		}
		if vs.messages.count(vmCaller) != 0 {
			t.Fatalf("message written to the caller's inbox")
		}

		rec = vs.postMessage(token, "audio/webm", strings.NewReader("again"), nil)
		if rec.Code != http.StatusGone {
			t.Fatalf("replayed POST = %d, want 410", rec.Code)
		}
		if vs.messages.count(vmCallee) != 1 || vs.storage.saved() != 1 {
			t.Fatalf("replay wrote: messages=%d files=%d", vs.messages.count(vmCallee), vs.storage.saved())
		}
	})

	tests := []struct {
		name        string
		token       func(vs *voicemailServer) string
		contentType string
		body        io.Reader
		header      map[string]string
		want        int
	}{
		{
			name:        "unknown token",
			token:       func(*voicemailServer) string { return "unknown-token" },
			contentType: "audio/webm", body: strings.NewReader("m"), want: http.StatusNotFound,
		},
		{
			name: "expired token",
			token: func(vs *voicemailServer) string {
				token := vs.mint(t)
				vs.advance(services.VoicemailTokenTTL + time.Second)
				return token
			},
			contentType: "audio/webm", body: strings.NewReader("m"), want: http.StatusGone,
		},
		{name: "wrong content type", contentType: "application/json", body: strings.NewReader("{}"), want: http.StatusUnsupportedMediaType},
		{name: "missing content type", body: strings.NewReader("m"), want: http.StatusUnsupportedMediaType},
		{name: "empty body", contentType: "audio/webm", body: strings.NewReader(""), want: http.StatusBadRequest},
		{
			name: "declared too large", contentType: "audio/webm",
			body: strings.NewReader(strings.Repeat("a", models.MaxMessageBytes+1)), want: http.StatusRequestEntityTooLarge,
		},
		{
			name: "streamed too large", contentType: "audio/webm",
			body: unsizedReader{strings.NewReader(strings.Repeat("a", models.MaxMessageBytes+1))}, want: http.StatusRequestEntityTooLarge,
		},
		{
			name: "declared duration too long", contentType: "audio/webm", body: strings.NewReader("m"),
			header: map[string]string{voicemailDurationHeader: "600"}, want: http.StatusRequestEntityTooLarge,
		},
		{
			name: "malformed duration", contentType: "audio/webm", body: strings.NewReader("m"),
			header: map[string]string{voicemailDurationHeader: "soon"}, want: http.StatusBadRequest,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vs := newVoicemailServer(t)
			token := ""
			if tc.token != nil {
				token = tc.token(vs)
			} else {
				token = vs.mint(t)
			}
			rec := vs.postMessage(token, tc.contentType, tc.body, tc.header)
			if rec.Code != tc.want {
				t.Fatalf("POST = %d, want %d (%s)", rec.Code, tc.want, rec.Body)
			}
			if strings.Contains(rec.Body.String(), token) {
				t.Fatalf("error body echoes the token: %s", rec.Body)
			}
			if vs.messages.count(vmCallee) != 0 || vs.storage.saved() != 0 {
				t.Fatalf("rejected upload wrote: messages=%d files=%d", vs.messages.count(vmCallee), vs.storage.saved())
			}
		})
	}
}

// TestVoicemailRoutesNeedNoSession: with an Auth that rejects every session and
// no cookie sent, the voicemail routes still reach their handlers (they are
// token-authenticated), while a session-protected route is 401.
func TestVoicemailRoutesNeedNoSession(t *testing.T) {
	vs := newVoicemailServer(t)
	vs.greeting(t, "hello", "audio/webm")
	token := vs.mint(t)

	if rec := vs.getGreeting(token); rec.Code != http.StatusOK {
		t.Fatalf("GET greeting without cookie = %d, want 200", rec.Code)
	}
	if rec := vs.postMessage(token, "audio/webm", strings.NewReader("m"), nil); rec.Code != http.StatusCreated {
		t.Fatalf("POST message without cookie = %d, want 201", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/homes/10002/messages", nil)
	rec := httptest.NewRecorder()
	vs.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("protected inbox route without cookie = %d, want 401", rec.Code)
	}
}

// TestRedactPath: the request log never carries a voicemail token.
func TestRedactPath(t *testing.T) {
	tests := map[string]string{
		"/api/voicemail/abc123/greeting": "/api/voicemail/:token/greeting",
		"/api/voicemail/abc123/message":  "/api/voicemail/:token/message",
		"/api/voicemail/abc123":          "/api/voicemail/:token",
		"/api/voicemail/":                "/api/voicemail/",
		"/api/homes/10001/messages":      "/api/homes/10001/messages",
	}
	for in, want := range tests {
		if got := redactPath(in); got != want {
			t.Fatalf("redactPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMachineAnsweredWireFormat pins the exact MACHINE_ANSWERED JSON the
// frontend parses.
func TestMachineAnsweredWireFormat(t *testing.T) {
	data, err := json.Marshal(newMachineAnsweredMessage(services.VoicemailOffer{
		Token:       "tok_-123",
		CalleeHome:  10002,
		MaxSeconds:  120,
		HasGreeting: true,
		ExpiresAt:   time.Now(),
	}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"type":"MACHINE_ANSWERED","token":"tok_-123","toHome":10002,"maxSeconds":120,"hasGreeting":true}`
	if string(data) != want {
		t.Fatalf("MACHINE_ANSWERED = %s\nwant              %s", data, want)
	}
}

// readMachineAnswered reads frames until a MACHINE_ANSWERED arrives (fatal on
// timeout), skipping other frames.
func readMachineAnswered(t *testing.T, conn *websocket.Conn, within time.Duration) machineAnsweredMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("readMachineAnswered: %v", err)
		}
		var env inboundEnvelope
		if json.Unmarshal(data, &env) != nil || env.Type != msgTypeMachineAnswered {
			continue
		}
		var msg machineAnsweredMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("decode MACHINE_ANSWERED: %v", err)
		}
		return msg
	}
}

// expectNoMachineAnswered asserts no MACHINE_ANSWERED arrives within the window.
func expectNoMachineAnswered(t *testing.T, conn *websocket.Conn, within time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var env inboundEnvelope
		if json.Unmarshal(data, &env) == nil && env.Type == msgTypeMachineAnswered {
			t.Fatalf("unexpected MACHINE_ANSWERED: %s", data)
		}
	}
}

// TestMachineAnsweredToDialingMemberOnly: the token goes to the dialing
// member's connection and not to a housemate's; with no known member it falls
// back to every connection of the caller home; another home never gets it.
func TestMachineAnsweredToDialingMemberOnly(t *testing.T) {
	const dialer = callerBrowserMemberID
	const housemate = "66666666-6666-4666-8666-666666666666"

	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"caller-token": {Home: vmCaller, MemberName: "caller"},
		"callee-token": {Home: vmCallee, MemberName: "callee"},
	}}
	hub := NewHub(newFakePresence(), fakeCall{}, auth, OriginPolicy{Allowed: []string{"localhost:5173"}}, testLiveKitPublicURL)
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()

	dialerConn := dialHubWS(t, ts.URL, "caller-token", dialer)
	defer func() { _ = dialerConn.Close(websocket.StatusNormalClosure, "") }()
	housemateConn := dialHubWS(t, ts.URL, "caller-token", housemate)
	defer func() { _ = housemateConn.Close(websocket.StatusNormalClosure, "") }()
	calleeConn := dialHubWS(t, ts.URL, "callee-token", answererMemberID)
	defer func() { _ = calleeConn.Close(websocket.StatusNormalClosure, "") }()
	waitForConns(t, hub, 3, 2*time.Second)

	hub.MachineAnswered(vmCaller, dialer, services.VoicemailOffer{Token: "vm-token", CalleeHome: vmCallee, MaxSeconds: 120})
	got := readMachineAnswered(t, dialerConn, 3*time.Second)
	want := machineAnsweredMessage{Type: msgTypeMachineAnswered, Token: "vm-token", ToHome: int(vmCallee), MaxSeconds: 120}
	if got != want {
		t.Fatalf("MACHINE_ANSWERED = %+v, want %+v", got, want)
	}

	// Fallback: unknown dialing member -> every connection of the caller home.
	// The housemate's FIRST MACHINE_ANSWERED must be this fallback one, which
	// proves it never received the member-addressed token above. (A timed-out
	// read closes a coder/websocket connection, so negative checks come last.)
	hub.MachineAnswered(vmCaller, "", services.VoicemailOffer{Token: "vm-fallback", CalleeHome: vmCallee, MaxSeconds: 120})
	if got := readMachineAnswered(t, dialerConn, 3*time.Second); got.Token != "vm-fallback" {
		t.Fatalf("dialer fallback token = %q, want vm-fallback", got.Token)
	}
	if got := readMachineAnswered(t, housemateConn, 3*time.Second); got.Token != "vm-fallback" {
		t.Fatalf("housemate's first MACHINE_ANSWERED token = %q, want vm-fallback (the member-addressed token leaked)", got.Token)
	}
	expectNoMachineAnswered(t, calleeConn, 300*time.Millisecond)
}
