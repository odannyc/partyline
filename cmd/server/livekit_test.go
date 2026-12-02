package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
)

// decodeJWT splits a compact JWT and returns its decoded claims plus the raw
// signing input and signature, so a test can both inspect the payload and
// verify the HMAC independently of the adapter.
func decodeJWT(t *testing.T, tok string) (claims map[string]any, signingInput, sig string) {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token does not have 3 dot-separated parts: %q", tok)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	claims = map[string]any{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	return claims, parts[0] + "." + parts[1], parts[2]
}

// verifyHS256 recomputes the HMAC-SHA256 over signingInput with secret and
// reports whether it matches the token's signature.
func verifyHS256(signingInput, sig, secret string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(signingInput))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(sig))
}

// TestRoomNameMapsHomeToOneRoom asserts the home->room mapping is the
// deterministic "home-<number>" the design requires, so every operation for a
// home addresses the same single room.
func TestRoomNameMapsHomeToOneRoom(t *testing.T) {
	tests := []struct {
		home models.HomeNumber
		want string
	}{
		{10000, "home-10000"},
		{10001, "home-10001"},
		{54321, "home-54321"},
	}
	for _, tt := range tests {
		if got := roomName(tt.home); got != tt.want {
			t.Fatalf("roomName(%d) = %q, want %q", tt.home, got, tt.want)
		}
	}
}

// TestHTTPBaseNormalizesScheme asserts the ws(s):// signaling URL is normalized
// to the http(s):// base the RoomService API is served from, and that an
// already-http URL is left untouched.
func TestHTTPBaseNormalizesScheme(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"ws://livekit:7880", "http://livekit:7880"},
		{"wss://livekit.example:443", "https://livekit.example:443"},
		{"http://localhost:7880", "http://localhost:7880"},
		{"https://localhost:7880", "https://localhost:7880"},
	}
	for _, tt := range tests {
		if got := httpBase(tt.in); got != tt.want {
			t.Fatalf("httpBase(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestMintTokenIsScopedAndSigned covers Requirement 9.2: a participant token is
// a valid HS256 JWT signed with the API secret, carries the issuer (API key),
// the participant identity, and a video grant scoped to EXACTLY the one room
// for the home — so a token for one line can never join another.
func TestMintTokenIsScopedAndSigned(t *testing.T) {
	const key = "devkey"
	const secret = "devsecret"
	a := newLiveKitAdapter("ws://livekit:7880", key, secret)

	const home = models.HomeNumber(10002)
	const identity = "m-callee"

	tok, err := a.MintToken(context.Background(), home, identity)
	if err != nil {
		t.Fatalf("MintToken: %v", err)
	}

	claims, signingInput, sig := decodeJWT(t, tok)

	// Signed with the secret (tamper-evident).
	if !verifyHS256(signingInput, sig, secret) {
		t.Fatalf("token signature does not verify against the API secret")
	}
	// A token signed with the WRONG secret must not verify (negative control).
	if verifyHS256(signingInput, sig, "not-the-secret") {
		t.Fatalf("token verified against a wrong secret; signing is not secret-bound")
	}

	if claims["iss"] != key {
		t.Fatalf("iss = %v, want %q (API key)", claims["iss"], key)
	}
	if claims["identity"] != identity {
		t.Fatalf("identity claim = %v, want %q", claims["identity"], identity)
	}

	video, ok := claims["video"].(map[string]any)
	if !ok {
		t.Fatalf("video grant missing or wrong type: %T", claims["video"])
	}
	if video["room"] != roomName(home) {
		t.Fatalf("video.room = %v, want %q (scoped to the one home room)", video["room"], roomName(home))
	}
	if video["roomJoin"] != true {
		t.Fatalf("video.roomJoin = %v, want true", video["roomJoin"])
	}
}

// TestMintTokensAreDistinctPerParticipant asserts two participants in the SAME
// room get distinct tokens (each bound to its own identity), which is what lets
// the service admit the answerer and the remote caller with scoped
// per-participant tokens.
func TestMintTokensAreDistinctPerParticipant(t *testing.T) {
	a := newLiveKitAdapter("ws://livekit:7880", "devkey", "devsecret")
	const home = models.HomeNumber(10002)

	a1, err := a.MintToken(context.Background(), home, "answerer")
	if err != nil {
		t.Fatalf("MintToken(answerer): %v", err)
	}
	a2, err := a.MintToken(context.Background(), home, "caller-10001")
	if err != nil {
		t.Fatalf("MintToken(caller): %v", err)
	}
	if a1 == a2 {
		t.Fatalf("tokens for two participants are identical, want distinct per-participant tokens")
	}
}

// TestMintTokenRequiresCredentials asserts the adapter refuses to mint a token
// with no API key/secret rather than emitting an unsigned/unusable token.
func TestMintTokenRequiresCredentials(t *testing.T) {
	a := newLiveKitAdapter("ws://livekit:7880", "", "")
	if _, err := a.MintToken(context.Background(), 10001, "m-1"); err == nil {
		t.Fatalf("MintToken with no credentials returned nil error, want failure")
	}
}

// TestEnsureAndCloseRoomCallTwirp drives the room lifecycle against an httptest
// server standing in for the LiveKit RoomService, asserting EnsureRoom POSTs
// CreateRoom with the home's room name and CloseRoom POSTs DeleteRoom, each
// authenticated with a bearer admin token. This covers Requirements 9.1 and 9.3
// (room created on demand, torn down on close) without a real LiveKit server.
func TestEnsureAndCloseRoomCallTwirp(t *testing.T) {
	const secret = "devsecret"

	type captured struct {
		path string
		auth string
		body map[string]any
	}
	var calls []captured

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		calls = append(calls, captured{
			path: r.URL.Path,
			auth: r.Header.Get("Authorization"),
			body: body,
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	// Point the adapter at the test server (already http://), with real creds
	// so the admin token is signed.
	a := newLiveKitAdapter(srv.URL, "devkey", secret)
	const home = models.HomeNumber(10002)
	ctx := context.Background()

	name, err := a.EnsureRoom(ctx, home)
	if err != nil {
		t.Fatalf("EnsureRoom: %v", err)
	}
	if name != roomName(home) {
		t.Fatalf("EnsureRoom name = %q, want %q", name, roomName(home))
	}
	if err := a.CloseRoom(ctx, home); err != nil {
		t.Fatalf("CloseRoom: %v", err)
	}

	if len(calls) != 2 {
		t.Fatalf("expected 2 RoomService calls (CreateRoom, DeleteRoom), got %d: %+v", len(calls), calls)
	}

	create := calls[0]
	if !strings.HasSuffix(create.path, "/twirp/livekit.RoomService/CreateRoom") {
		t.Fatalf("first call path = %q, want CreateRoom", create.path)
	}
	if create.body["name"] != roomName(home) {
		t.Fatalf("CreateRoom name = %v, want %q", create.body["name"], roomName(home))
	}
	if !strings.HasPrefix(create.auth, "Bearer ") {
		t.Fatalf("CreateRoom missing bearer auth: %q", create.auth)
	}
	// The admin token is a JWT signed with the secret.
	_, si, sig := decodeJWT(t, strings.TrimPrefix(create.auth, "Bearer "))
	if !verifyHS256(si, sig, secret) {
		t.Fatalf("admin token signature does not verify against the API secret")
	}

	del := calls[1]
	if !strings.HasSuffix(del.path, "/twirp/livekit.RoomService/DeleteRoom") {
		t.Fatalf("second call path = %q, want DeleteRoom", del.path)
	}
	if del.body["room"] != roomName(home) {
		t.Fatalf("DeleteRoom room = %v, want %q", del.body["room"], roomName(home))
	}
}

// TestEnsureRoomSurfacesServerError asserts a non-2xx RoomService response is
// returned as an error (which the call service wraps as the non-fatal
// ErrRoomUnavailable and reverts the line), rather than being silently ignored.
func TestEnsureRoomSurfacesServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"msg":"boom"}`, http.StatusInternalServerError)
	}))
	defer srv.Close()

	a := newLiveKitAdapter(srv.URL, "devkey", "devsecret")
	if _, err := a.EnsureRoom(context.Background(), 10001); err == nil {
		t.Fatalf("EnsureRoom against a 500 returned nil error, want failure")
	}
}
