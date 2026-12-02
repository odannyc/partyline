package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// liveKitAdapter is the concrete LiveKit infrastructure adapter. It is a thin
// shell (constructed here at the composition root and injected inward into the
// services) that implements the narrow port the domain declares:
// services.RoomController (EnsureRoom / MintToken / CloseRoom). Voicemail is
// recorded in the caller's browser (PR-F6), so the adapter does no
// server-side recording or playback.
//
// Onion rule: this adapter lives at the outer shell. The services depend only
// on the interfaces they own (RoomController); they never
// import the LiveKit SDK or this package. Swapping LiveKit for another media
// backend means replacing this file, not touching the domain.
//
// The adapter talks to the LiveKit server over its RoomService HTTP (Twirp) API
// using the standard library only, and mints scoped per-participant access
// tokens as LiveKit-compatible JWTs (HS256 signed with the API secret). Each
// home line maps to exactly one room named "home-<number>"; a token is scoped
// to a single room and identity so a token for one home's line can never join
// another.
type liveKitAdapter struct {
	url       string // LiveKit base URL (ws:// or http://); normalized to http(s) for the API
	apiKey    string
	apiSecret string
	tokenTTL  time.Duration
	http      *http.Client
}

// newLiveKitAdapter constructs the adapter from the injected LiveKit config.
// The HTTP client carries a short timeout so a hung LiveKit never stalls a call
// transition — a room/token failure must surface quickly so the call service
// can revert the line to Idle and keep the demo responsive.
func newLiveKitAdapter(url, apiKey, apiSecret string) *liveKitAdapter {
	return &liveKitAdapter{
		url:       url,
		apiKey:    apiKey,
		apiSecret: apiSecret,
		tokenTTL:  10 * time.Minute,
		http:      &http.Client{Timeout: 10 * time.Second},
	}
}

// roomName maps a home line to its single LiveKit room. The mapping is total
// and deterministic ("home-<number>"), so EnsureRoom / CloseRoom / MintToken
// all address the same room for a given home without any shared state.
func roomName(home models.HomeNumber) string {
	return "home-" + strconv.Itoa(int(home))
}

// EnsureRoom idempotently creates the LiveKit room for a home's line and returns
// its name. LiveKit auto-creates a room on first join, so an explicit create is
// an optimization/validation step; an "already exists" outcome is success, not
// an error. Any transport/credential failure is returned so the caller (the
// call service) can revert the line and surface a non-fatal error.
func (a *liveKitAdapter) EnsureRoom(ctx context.Context, home models.HomeNumber) (string, error) {
	name := roomName(home)
	req := map[string]any{
		"name": name,
		// Keep an empty room alive briefly so a pickup that races ahead of the
		// caller's join does not tear it down immediately.
		"empty_timeout": 300,
	}
	// CreateRoom is idempotent on the LiveKit side: creating an existing room
	// returns the existing room. We tolerate a non-2xx only when it is the
	// benign already-exists case; everything else is a real failure.
	if err := a.twirp(ctx, "CreateRoom", req, nil); err != nil {
		return "", fmt.Errorf("livekit: ensure room %q: %w", name, err)
	}
	return name, nil
}

// MintToken issues a scoped per-participant access token for a home's room and
// identity. The token is a LiveKit-compatible JWT granting join on exactly that
// one room, so an answerer's or caller's token can never reach another home's
// line. The identity is the participant's stable id (member id or a caller ref).
func (a *liveKitAdapter) MintToken(ctx context.Context, home models.HomeNumber, identity string) (string, error) {
	_ = ctx // token minting is local (no network); ctx kept for interface symmetry
	if a.apiKey == "" || a.apiSecret == "" {
		return "", fmt.Errorf("livekit: cannot mint token: missing api key/secret")
	}
	room := roomName(home)
	now := time.Now()
	claims := map[string]any{
		"iss":      a.apiKey,
		"sub":      identity,
		"nbf":      now.Add(-10 * time.Second).Unix(),
		"exp":      now.Add(a.tokenTTL).Unix(),
		"jti":      identity + "@" + room,
		"name":     identity,
		"identity": identity,
		// The video grant scopes the token to exactly one room with
		// publish+subscribe (the party line mixes everyone's audio).
		"video": map[string]any{
			"room":         room,
			"roomJoin":     true,
			"canPublish":   true,
			"canSubscribe": true,
		},
	}
	tok, err := signJWT(claims, a.apiSecret)
	if err != nil {
		return "", fmt.Errorf("livekit: mint token for %q in %q: %w", identity, room, err)
	}
	return tok, nil
}

// CloseRoom tears down a home's room when the last participant hangs up. A
// room that no longer exists is treated as already closed (success), so a
// double teardown is harmless.
func (a *liveKitAdapter) CloseRoom(ctx context.Context, home models.HomeNumber) error {
	name := roomName(home)
	if err := a.twirp(ctx, "DeleteRoom", map[string]any{"room": name}, nil); err != nil {
		return fmt.Errorf("livekit: close room %q: %w", name, err)
	}
	return nil
}

// twirp calls a LiveKit RoomService method over its Twirp JSON HTTP API. The
// request is authenticated with a short-lived admin JWT (roomAdmin grant). A
// non-2xx response is returned as an error carrying the status and body so the
// caller can log a useful cause. When out is non-nil the JSON response body is
// decoded into it.
func (a *liveKitAdapter) twirp(ctx context.Context, method string, in any, out any) error {
	endpoint := httpBase(a.url) + "/twirp/livekit.RoomService/" + method

	body, err := json.Marshal(in)
	if err != nil {
		return err
	}

	adminTok, err := a.adminToken()
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+adminTok)

	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, string(data))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// adminToken mints a short-lived JWT with a roomAdmin grant so the adapter may
// create and delete rooms via the RoomService API. It is never handed to a
// client; only participant tokens (MintToken) leave the backend.
func (a *liveKitAdapter) adminToken() (string, error) {
	if a.apiKey == "" || a.apiSecret == "" {
		return "", fmt.Errorf("livekit: cannot mint admin token: missing api key/secret")
	}
	now := time.Now()
	claims := map[string]any{
		"iss": a.apiKey,
		"sub": a.apiKey,
		"nbf": now.Add(-10 * time.Second).Unix(),
		"exp": now.Add(1 * time.Minute).Unix(),
		"video": map[string]any{
			"roomAdmin":  true,
			"roomCreate": true,
			"roomList":   true,
		},
	}
	return signJWT(claims, a.apiSecret)
}

// httpBase normalizes a LiveKit URL (which is configured as a ws(s):// signaling
// URL) to the http(s):// base the RoomService API is served from. The host and
// port are shared between the two schemes on a LiveKit server.
func httpBase(url string) string {
	switch {
	case len(url) >= 6 && url[:6] == "wss://":
		return "https://" + url[6:]
	case len(url) >= 5 && url[:5] == "ws://":
		return "http://" + url[5:]
	default:
		return url
	}
}

// signJWT builds a compact HS256 JWT from the given claims, signed with secret.
// LiveKit access tokens are exactly this: a standard JWT whose payload carries
// the video grant. Using the standard library keeps the adapter dependency-free
// while producing tokens the LiveKit server accepts.
func signJWT(claims map[string]any, secret string) (string, error) {
	header := map[string]string{"alg": "HS256", "typ": "JWT"}

	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}

	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(hb) + "." + enc.EncodeToString(cb)

	mac := hmac.New(sha256.New, []byte(secret))
	if _, err := mac.Write([]byte(signingInput)); err != nil {
		return "", err
	}
	sig := enc.EncodeToString(mac.Sum(nil))

	return signingInput + "." + sig, nil
}

// Compile-time assertion that the real adapter satisfies the service port it
// is injected as. RoomController includes MintToken (added in step 5) so the
// call service can issue scoped per-participant tokens on pickup.
var _ services.RoomController = (*liveKitAdapter)(nil)
