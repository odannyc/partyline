package services

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// fakeAuthSessionStore is an in-memory stand-in for store.AuthSessionStore. It
// mirrors the Postgres backing precisely for the purposes of these tests:
//   - rows are keyed by the token HASH (never the plaintext), so the store only
//     ever sees hashes — the same posture the real table enforces;
//   - each InsertAuthSession creates an INDEPENDENT row (two issues for the same
//     home yield two rows), so per-browser independence can be exercised;
//   - a missing hash resolves to store.ErrNotFound (unknown/revoked token) and
//     delete-by-missing-hash is an idempotent no-op;
//   - an empty member name is stored as "" (the model's NULL rendering).
//
// It records inserted hashes so a test can assert the plaintext is never what
// gets stored.
type fakeAuthSessionStore struct {
	rows map[string]models.AuthSession // key: hex(tokenHash)
}

func newFakeAuthSessionStore() *fakeAuthSessionStore {
	return &fakeAuthSessionStore{rows: map[string]models.AuthSession{}}
}

func (f *fakeAuthSessionStore) InsertAuthSession(_ context.Context, home models.HomeNumber, memberName string, tokenHash []byte, expiresAt time.Time) (models.AuthSession, error) {
	sess := models.AuthSession{Home: home, MemberName: memberName, ExpiresAt: expiresAt}
	f.rows[hex.EncodeToString(tokenHash)] = sess
	return sess, nil
}

func (f *fakeAuthSessionStore) GetAuthSessionByHash(_ context.Context, tokenHash []byte) (models.AuthSession, error) {
	sess, ok := f.rows[hex.EncodeToString(tokenHash)]
	if !ok {
		return models.AuthSession{}, store.ErrNotFound
	}
	return sess, nil
}

func (f *fakeAuthSessionStore) UpdateAuthSessionNameByHash(_ context.Context, tokenHash []byte, memberName string) (models.AuthSession, error) {
	key := hex.EncodeToString(tokenHash)
	sess, ok := f.rows[key]
	if !ok {
		return models.AuthSession{}, store.ErrNotFound
	}
	sess.MemberName = memberName
	f.rows[key] = sess
	return sess, nil
}

func (f *fakeAuthSessionStore) DeleteAuthSessionByHash(_ context.Context, tokenHash []byte) error {
	delete(f.rows, hex.EncodeToString(tokenHash))
	return nil
}

// fixedClock returns a controllable clock function closing over a pointer so a
// test can advance "now" between issue and resolve to exercise absolute expiry
// without sleeping.
func fixedClock(now *time.Time) func() time.Time {
	return func() time.Time { return *now }
}

// TestIssueSessionReturnsPlaintextOnceAndStoresOnlyHash asserts that issuing a
// session returns a non-empty plaintext token, persists ONLY its SHA-256 hash
// (the stored key never equals the plaintext), records the remembered member
// name, and that resolving returns that name alongside the home (Req 18.1,
// 18.2; design Property 8).
func TestIssueSessionReturnsPlaintextOnceAndStoresOnlyHash(t *testing.T) {
	tests := []struct {
		name       string
		home       models.HomeNumber
		memberName string
	}{
		{name: "with remembered name", home: 10000, memberName: "Alice"},
		{name: "without a name yet", home: 10042, memberName: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeAuthSessionStore()
			svc := NewAuthService(fs)

			tok, err := svc.IssueSession(context.Background(), tc.home, tc.memberName)
			if err != nil {
				t.Fatalf("IssueSession: unexpected error: %v", err)
			}
			if tok.Plaintext == "" {
				t.Fatal("IssueSession: expected a non-empty plaintext token")
			}
			if tok.ExpiresAt.IsZero() {
				t.Fatal("IssueSession: expected a non-zero absolute expiry")
			}

			// Exactly one row stored, and it is keyed by the HASH, never the
			// plaintext: the plaintext must not be recoverable from the store.
			if len(fs.rows) != 1 {
				t.Fatalf("IssueSession: want exactly 1 stored row, got %d", len(fs.rows))
			}
			wantKey := hex.EncodeToString(hashToken(tok.Plaintext))
			if _, ok := fs.rows[wantKey]; !ok {
				t.Fatal("IssueSession: stored row is not keyed by the token hash")
			}
			if _, ok := fs.rows[tok.Plaintext]; ok {
				t.Fatal("IssueSession: plaintext token must never be used as the stored key")
			}
			// The hash must differ from the plaintext bytes.
			if bytes.Equal(hashToken(tok.Plaintext), []byte(tok.Plaintext)) {
				t.Fatal("IssueSession: stored hash must not equal the plaintext token")
			}

			// Resolve returns the home AND the remembered name.
			got, err := svc.ResolveSession(context.Background(), tok.Plaintext)
			if err != nil {
				t.Fatalf("ResolveSession: unexpected error: %v", err)
			}
			if got.Home != tc.home {
				t.Errorf("ResolveSession: home = %d, want %d", got.Home, tc.home)
			}
			if got.MemberName != tc.memberName {
				t.Errorf("ResolveSession: name = %q, want %q", got.MemberName, tc.memberName)
			}
		})
	}
}

// TestIssueSessionNeverPersistsPlaintext asserts, more strongly than the
// key-inequality check above, that the plaintext token appears NOWHERE in the
// persisted state — not as a stored key and not inside any stored row's value.
// This pins design Property 8 / Req 18.2 ("SHALL NOT persist or log the
// plaintext token"): a dump of everything the store holds must never contain
// the plaintext, so a leaked database row can never be turned back into a
// usable token. Table-driven across homes with and without a remembered name.
func TestIssueSessionNeverPersistsPlaintext(t *testing.T) {
	tests := []struct {
		name       string
		home       models.HomeNumber
		memberName string
	}{
		{name: "with remembered name", home: 10000, memberName: "Alice"},
		{name: "without a name yet", home: 23456, memberName: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeAuthSessionStore()
			svc := NewAuthService(fs)

			tok, err := svc.IssueSession(context.Background(), tc.home, tc.memberName)
			if err != nil {
				t.Fatalf("IssueSession: %v", err)
			}

			// Scan every persisted key AND every persisted value for the
			// plaintext token. The store only ever sees the hash (the key) and
			// the AuthSession row (home / remembered name / expiry) — none of
			// which is derived from the plaintext.
			for key, row := range fs.rows {
				if strings.Contains(key, tok.Plaintext) {
					t.Fatalf("plaintext token leaked into a stored key: %q", key)
				}
				dump := fmt.Sprintf("%+v", row)
				if strings.Contains(dump, tok.Plaintext) {
					t.Fatalf("plaintext token leaked into a stored value: %q", dump)
				}
			}

			// And it must still resolve (so we proved confidentiality without
			// breaking the round-trip): the hash of the plaintext is the key.
			if _, ok := fs.rows[hex.EncodeToString(hashToken(tok.Plaintext))]; !ok {
				t.Fatal("expected the row to be keyed by the token hash")
			}
		})
	}
}

// TestResolveSessionFailsClosed asserts resolve succeeds for a valid token and
// fails closed (ErrSessionInvalid) for empty, unknown, expired, and revoked
// tokens — and that an expired row is cleaned up opportunistically (Req 18.3,
// 18.5; design Property 8).
func TestResolveSessionFailsClosed(t *testing.T) {
	now := time.Date(2024, 10, 31, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		// prepare returns the token to resolve and may mutate the store/clock.
		prepare func(t *testing.T, svc *authService, fs *fakeAuthSessionStore, clk *time.Time) string
		wantErr error
	}{
		{
			name: "valid token resolves",
			prepare: func(t *testing.T, svc *authService, _ *fakeAuthSessionStore, _ *time.Time) string {
				tok, err := svc.IssueSession(context.Background(), 10000, "Alice")
				if err != nil {
					t.Fatalf("IssueSession: %v", err)
				}
				return tok.Plaintext
			},
			wantErr: nil,
		},
		{
			name: "empty token fails closed",
			prepare: func(_ *testing.T, _ *authService, _ *fakeAuthSessionStore, _ *time.Time) string {
				return ""
			},
			wantErr: ErrSessionInvalid,
		},
		{
			name: "unknown token fails closed",
			prepare: func(_ *testing.T, _ *authService, _ *fakeAuthSessionStore, _ *time.Time) string {
				return "this-token-was-never-issued"
			},
			wantErr: ErrSessionInvalid,
		},
		{
			name: "expired token fails closed and is cleaned up",
			prepare: func(t *testing.T, svc *authService, fs *fakeAuthSessionStore, clk *time.Time) string {
				tok, err := svc.IssueSession(context.Background(), 10000, "Alice")
				if err != nil {
					t.Fatalf("IssueSession: %v", err)
				}
				// Advance the clock to exactly the expiry; resolve must treat
				// "now >= expiresAt" as invalid.
				*clk = tok.ExpiresAt
				return tok.Plaintext
			},
			wantErr: ErrSessionInvalid,
		},
		{
			name: "revoked token fails closed",
			prepare: func(t *testing.T, svc *authService, _ *fakeAuthSessionStore, _ *time.Time) string {
				tok, err := svc.IssueSession(context.Background(), 10000, "Alice")
				if err != nil {
					t.Fatalf("IssueSession: %v", err)
				}
				if err := svc.RevokeSession(context.Background(), tok.Plaintext); err != nil {
					t.Fatalf("RevokeSession: %v", err)
				}
				return tok.Plaintext
			},
			wantErr: ErrSessionInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clk := now
			fs := newFakeAuthSessionStore()
			svc := newAuthServiceWithClock(fs, defaultSessionTTL, fixedClock(&clk))

			token := tc.prepare(t, svc, fs, &clk)
			_, err := svc.ResolveSession(context.Background(), token)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ResolveSession: err = %v, want %v", err, tc.wantErr)
			}
			// The expired case must clean up its row opportunistically.
			if tc.name == "expired token fails closed and is cleaned up" {
				if len(fs.rows) != 0 {
					t.Errorf("expired resolve must delete the row, %d left", len(fs.rows))
				}
			}
		})
	}
}

// TestRevokeSessionMakesLaterResolvesFail asserts that once a session is
// revoked, every later resolve fails closed, and that revoking an unknown/empty
// token is an idempotent no-op (Req 18.6; design Property 8).
func TestRevokeSessionMakesLaterResolvesFail(t *testing.T) {
	fs := newFakeAuthSessionStore()
	svc := NewAuthService(fs)
	ctx := context.Background()

	tok, err := svc.IssueSession(ctx, 10000, "Alice")
	if err != nil {
		t.Fatalf("IssueSession: %v", err)
	}
	// Resolves before revoke.
	if _, err := svc.ResolveSession(ctx, tok.Plaintext); err != nil {
		t.Fatalf("ResolveSession before revoke: %v", err)
	}
	// Revoke, then every later resolve must fail closed.
	if err := svc.RevokeSession(ctx, tok.Plaintext); err != nil {
		t.Fatalf("RevokeSession: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := svc.ResolveSession(ctx, tok.Plaintext); !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("ResolveSession after revoke (attempt %d): err = %v, want ErrSessionInvalid", i, err)
		}
	}
	// Idempotent no-op revokes.
	if err := svc.RevokeSession(ctx, tok.Plaintext); err != nil {
		t.Errorf("RevokeSession (already revoked): %v", err)
	}
	if err := svc.RevokeSession(ctx, ""); err != nil {
		t.Errorf("RevokeSession (empty token): %v", err)
	}
	if err := svc.RevokeSession(ctx, "never-issued"); err != nil {
		t.Errorf("RevokeSession (unknown token): %v", err)
	}
}

// TestResolvedHomeEqualsLoggedInHome asserts the resolved home is exactly the
// home that was issued the session, across several distinct homes (design
// Property 8: resolveSession(t) succeeds ⟹ the resolved home is exactly the
// home that logged in).
func TestResolvedHomeEqualsLoggedInHome(t *testing.T) {
	fs := newFakeAuthSessionStore()
	svc := NewAuthService(fs)
	ctx := context.Background()

	homes := []models.HomeNumber{10000, 10001, 23456, 99999}
	for _, home := range homes {
		tok, err := svc.IssueSession(ctx, home, "")
		if err != nil {
			t.Fatalf("IssueSession(home=%d): %v", home, err)
		}
		got, err := svc.ResolveSession(ctx, tok.Plaintext)
		if err != nil {
			t.Fatalf("ResolveSession(home=%d): %v", home, err)
		}
		if got.Home != home {
			t.Errorf("resolved home = %d, want %d (the home that logged in)", got.Home, home)
		}
	}
}

// TestPerBrowserSessionIndependence asserts that two sessions issued for the
// SAME home resolve independently, and that revoking OR expiring one leaves the
// other fully resolvable (Req 18.9; design Property 8).
func TestPerBrowserSessionIndependence(t *testing.T) {
	const home models.HomeNumber = 10000

	t.Run("revoking one leaves the other", func(t *testing.T) {
		fs := newFakeAuthSessionStore()
		svc := NewAuthService(fs)
		ctx := context.Background()

		t1, err := svc.IssueSession(ctx, home, "Alice")
		if err != nil {
			t.Fatalf("IssueSession t1: %v", err)
		}
		t2, err := svc.IssueSession(ctx, home, "Bob")
		if err != nil {
			t.Fatalf("IssueSession t2: %v", err)
		}
		// Two independent rows for the same home.
		if len(fs.rows) != 2 {
			t.Fatalf("want 2 independent rows for the same home, got %d", len(fs.rows))
		}
		if t1.Plaintext == t2.Plaintext {
			t.Fatal("two issues must mint two distinct tokens")
		}

		// Revoke t1; t2 must still resolve with its own remembered name.
		if err := svc.RevokeSession(ctx, t1.Plaintext); err != nil {
			t.Fatalf("RevokeSession t1: %v", err)
		}
		if _, err := svc.ResolveSession(ctx, t1.Plaintext); !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("t1 after revoke: err = %v, want ErrSessionInvalid", err)
		}
		got2, err := svc.ResolveSession(ctx, t2.Plaintext)
		if err != nil {
			t.Fatalf("t2 after revoking t1 must still resolve: %v", err)
		}
		if got2.Home != home || got2.MemberName != "Bob" {
			t.Errorf("t2 resolved = {home:%d name:%q}, want {home:%d name:%q}", got2.Home, got2.MemberName, home, "Bob")
		}
	})

	t.Run("expiring one leaves the other", func(t *testing.T) {
		now := time.Date(2024, 10, 31, 12, 0, 0, 0, time.UTC)
		clk := now
		fs := newFakeAuthSessionStore()
		// Short TTL so the first session is expirable; the clock is advanced
		// between the two issues so they carry different absolute expiries.
		svc := newAuthServiceWithClock(fs, time.Hour, fixedClock(&clk))
		ctx := context.Background()

		t1, err := svc.IssueSession(ctx, home, "Alice")
		if err != nil {
			t.Fatalf("IssueSession t1: %v", err)
		}
		// Advance past t1's expiry, then issue t2 so t2 expires later.
		clk = t1.ExpiresAt.Add(time.Minute)
		t2, err := svc.IssueSession(ctx, home, "Bob")
		if err != nil {
			t.Fatalf("IssueSession t2: %v", err)
		}

		// t1 is now expired -> fails closed; t2 is still live -> resolves.
		if _, err := svc.ResolveSession(ctx, t1.Plaintext); !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("t1 after expiry: err = %v, want ErrSessionInvalid", err)
		}
		got2, err := svc.ResolveSession(ctx, t2.Plaintext)
		if err != nil {
			t.Fatalf("t2 after t1 expired must still resolve: %v", err)
		}
		if got2.Home != home || got2.MemberName != "Bob" {
			t.Errorf("t2 resolved = {home:%d name:%q}, want {home:%d name:%q}", got2.Home, got2.MemberName, home, "Bob")
		}
	})
}

// TestUpdateSessionNameAffectsOnlyThatSession asserts that changing the name on
// one session updates only that session's remembered name, never re-
// authenticates (the home is unchanged), and never touches another session of
// the same home (Req 18.10).
func TestUpdateSessionNameAffectsOnlyThatSession(t *testing.T) {
	const home models.HomeNumber = 10000
	fs := newFakeAuthSessionStore()
	svc := NewAuthService(fs)
	ctx := context.Background()

	t1, err := svc.IssueSession(ctx, home, "")
	if err != nil {
		t.Fatalf("IssueSession t1: %v", err)
	}
	t2, err := svc.IssueSession(ctx, home, "Bob")
	if err != nil {
		t.Fatalf("IssueSession t2: %v", err)
	}

	// Set the remembered name on t1 only.
	if err := svc.UpdateSessionName(ctx, t1.Plaintext, "Alice"); err != nil {
		t.Fatalf("UpdateSessionName t1: %v", err)
	}

	got1, err := svc.ResolveSession(ctx, t1.Plaintext)
	if err != nil {
		t.Fatalf("ResolveSession t1: %v", err)
	}
	if got1.Home != home {
		t.Errorf("UpdateSessionName must not re-authenticate: home = %d, want %d", got1.Home, home)
	}
	if got1.MemberName != "Alice" {
		t.Errorf("t1 name = %q, want %q", got1.MemberName, "Alice")
	}

	// t2 is untouched.
	got2, err := svc.ResolveSession(ctx, t2.Plaintext)
	if err != nil {
		t.Fatalf("ResolveSession t2: %v", err)
	}
	if got2.MemberName != "Bob" {
		t.Errorf("t2 name changed to %q, want it untouched at %q", got2.MemberName, "Bob")
	}

	// Updating an unknown/empty token fails closed.
	if err := svc.UpdateSessionName(ctx, "", "X"); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("UpdateSessionName(empty): err = %v, want ErrSessionInvalid", err)
	}
	if err := svc.UpdateSessionName(ctx, "never-issued", "X"); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("UpdateSessionName(unknown): err = %v, want ErrSessionInvalid", err)
	}
}
