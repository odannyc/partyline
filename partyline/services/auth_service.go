package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// defaultSessionTTL is the absolute lifetime of an issued Home Session. It is
// generous (30 days) so a browser stays logged in across reloads and reopens
// without re-entering the House Key, while still bounding how long a leaked
// cookie could be replayed. Expiry is absolute (set at issue), not sliding.
const defaultSessionTTL = 30 * 24 * time.Hour

// sessionTokenBytes is the number of cryptographically random bytes minted per
// token before URL-safe encoding (~32 bytes → 43 base64url chars). This is well
// beyond brute-force reach and mirrors the opaque, non-JWT posture of the
// design: the token carries no claims, it is just a random lookup key whose
// SHA-256 hash is stored.
const sessionTokenBytes = 32

// authService is the default AuthService implementation. It mints opaque
// session tokens, persists only their SHA-256 hash with an absolute expiry, and
// resolves/updates/revokes sessions by hash. AUTHENTICATION is Home-scoped; the
// member name on a session is remembered, non-authenticating convenience data.
//
// The clock is injectable so tests can drive expiry deterministically without
// sleeping; production uses time.Now. randRead is injectable only so a token
// generation failure can be exercised; production uses crypto/rand.
type authService struct {
	sessions store.AuthSessionStore
	ttl      time.Duration
	now      func() time.Time
	randRead func([]byte) (int, error)
}

// NewAuthService constructs an AuthService over the session store using the
// default session TTL and the real clock / crypto-random source. The
// composition root uses this; unit tests use newAuthServiceWithClock to inject
// a controllable clock (and TTL) so expiry is exercised without sleeping.
func NewAuthService(sessions store.AuthSessionStore) AuthService {
	return newAuthServiceWithClock(sessions, defaultSessionTTL, time.Now)
}

// newAuthServiceWithClock constructs an authService with an explicit TTL and
// clock. It exists so unit tests can issue a session, advance the clock past
// its expiry, and assert the session fails closed — all without sleeping.
func newAuthServiceWithClock(sessions store.AuthSessionStore, ttl time.Duration, now func() time.Time) *authService {
	return &authService{
		sessions: sessions,
		ttl:      ttl,
		now:      now,
		randRead: rand.Read,
	}
}

// IssueSession mints a fresh opaque token, persists only its SHA-256 hash with
// an absolute expiry plus the remembered member name, and returns the plaintext
// EXACTLY ONCE. The plaintext is never persisted or logged — it lives only in
// the returned SessionToken, which the caller sets as an httpOnly cookie. Each
// call inserts an INDEPENDENT row, so two browsers on the same home hold two
// separate sessions (Req 18.1, 18.2, 18.9).
func (s *authService) IssueSession(ctx context.Context, home models.HomeNumber, memberName string) (models.SessionToken, error) {
	plaintext, err := s.mintToken()
	if err != nil {
		return models.SessionToken{}, err
	}
	hash := hashToken(plaintext)
	expiresAt := s.now().Add(s.ttl)

	// Persist ONLY the hash (never the plaintext) with the absolute expiry and
	// the remembered member name (may be "").
	if _, err := s.sessions.InsertAuthSession(ctx, home, memberName, hash, expiresAt); err != nil {
		return models.SessionToken{}, fmt.Errorf("partyline/services: issue session: %w", err)
	}
	return models.SessionToken{Plaintext: plaintext, ExpiresAt: expiresAt}, nil
}

// ResolveSession validates a presented token and returns the authenticated home
// and remembered name. It FAILS CLOSED: an empty/unknown/revoked token yields
// ErrSessionInvalid, and an expired row is deleted opportunistically before the
// same invalid error is returned (so a reload never resurrects a dead session)
// (Req 18.3, 18.5).
func (s *authService) ResolveSession(ctx context.Context, token string) (models.AuthSession, error) {
	if token == "" {
		return models.AuthSession{}, ErrSessionInvalid
	}
	hash := hashToken(token)
	session, err := s.sessions.GetAuthSessionByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return models.AuthSession{}, ErrSessionInvalid
		}
		return models.AuthSession{}, fmt.Errorf("partyline/services: resolve session: %w", err)
	}
	// Absolute-expiry check. A row at or past its expiry is treated as invalid
	// and cleaned up opportunistically; a cleanup failure is non-fatal (the
	// reaper/next delete will catch it) and must not leak the session.
	if !s.now().Before(session.ExpiresAt) {
		_ = s.sessions.DeleteAuthSessionByHash(ctx, hash)
		return models.AuthSession{}, ErrSessionInvalid
	}
	return session, nil
}

// UpdateSessionName updates the remembered member name on the one session
// matched by the presented token, without re-authenticating and without
// affecting any other session (Req 18.10). An empty/unknown token yields
// ErrSessionInvalid. An expired session is NOT a valid target: it is cleaned up
// and reported invalid, matching ResolveSession's fail-closed posture.
func (s *authService) UpdateSessionName(ctx context.Context, token string, memberName string) error {
	if token == "" {
		return ErrSessionInvalid
	}
	hash := hashToken(token)
	// Resolve first so an expired/unknown token is rejected (and cleaned up)
	// before any mutation, keeping the fail-closed contract.
	if _, err := s.ResolveSession(ctx, token); err != nil {
		return err
	}
	if _, err := s.sessions.UpdateAuthSessionNameByHash(ctx, hash, memberName); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionInvalid
		}
		return fmt.Errorf("partyline/services: update session name: %w", err)
	}
	return nil
}

// RevokeSession deletes the session for the presented token (Leave Home /
// logout), affecting that one session only. Revoking an empty/unknown token is
// an idempotent no-op, and deleting by hash leaves every other session of the
// same home untouched (Req 18.6, 18.9).
func (s *authService) RevokeSession(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if err := s.sessions.DeleteAuthSessionByHash(ctx, hashToken(token)); err != nil {
		return fmt.Errorf("partyline/services: revoke session: %w", err)
	}
	return nil
}

// mintToken produces a cryptographically random, opaque, URL-safe token. It
// reads sessionTokenBytes of entropy and encodes them with the unpadded
// base64url alphabet so the token is safe to carry in a cookie without further
// escaping. The token carries no claims — it is a random lookup key.
func (s *authService) mintToken() (string, error) {
	buf := make([]byte, sessionTokenBytes)
	if _, err := s.randRead(buf); err != nil {
		return "", fmt.Errorf("partyline/services: mint session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// SessionTokenHash returns the hash a session token is stored under. The hub
// records it per WebSocket connection so a rekey can tell which connections
// belong to the kept session (PR-H4) without holding the plaintext token.
func SessionTokenHash(token string) []byte {
	return hashToken(token)
}

// hashToken returns the SHA-256 hash of a plaintext token. Only this hash is
// persisted and all lookups are by it, so the plaintext never needs to be
// stored: a stolen database row cannot be turned back into a usable token.
func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
