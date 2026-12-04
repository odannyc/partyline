package services

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/odannyc/partyline/partyline/models"
)

// authModelSession is the test model's record of one issued session.
type authModelSession struct {
	home models.HomeNumber
	name string
}

// TestProp_AuthSessionIssueResolveRevoke drives random sequences of
// IssueSession, ResolveSession, and RevokeSession across a few homes and
// browsers and checks after every step that:
//   - every live (issued, unrevoked) token resolves to exactly the home that
//     logged in, with its remembered member name;
//   - a revoked token never resolves again (ErrSessionInvalid);
//   - revoking one session leaves every other session, including other
//     sessions of the same home, resolvable;
//   - the store holds one row per live session, keyed by the token's SHA-256
//     hash, never by the plaintext.
//
// The clock is frozen, so expiry is out of scope here (covered by unit tests).
//
// Design Property 8 (Session integrity and revocability). Requirements 18.1,
// 18.2, 18.3, 18.6, 18.9.
func TestProp_AuthSessionIssueResolveRevoke(t *testing.T) {
	homes := []models.HomeNumber{10000, 10001, 54321}
	names := []string{"", "Alice", "Bob", "Grandma"}

	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		now := time.Date(2026, 10, 31, 20, 0, 0, 0, time.UTC)
		fs := newFakeAuthSessionStore()
		svc := newAuthServiceWithClock(fs, time.Hour, fixedClock(&now))

		live := map[string]authModelSession{} // plaintext token -> session
		var liveOrder []string                // deterministic draw order
		var revoked []string

		removeLive := func(tok string) {
			delete(live, tok)
			for i, s := range liveOrder {
				if s == tok {
					liveOrder = append(liveOrder[:i], liveOrder[i+1:]...)
					break
				}
			}
		}

		t.Repeat(map[string]func(*rapid.T){
			"issue": func(t *rapid.T) {
				home := rapid.SampledFrom(homes).Draw(t, "home")
				name := rapid.SampledFrom(names).Draw(t, "name")
				tok, err := svc.IssueSession(ctx, home, name)
				if err != nil {
					t.Fatalf("IssueSession(%d, %q): %v", home, name, err)
				}
				if _, dup := live[tok.Plaintext]; dup {
					t.Fatalf("IssueSession returned a token that is already live")
				}
				live[tok.Plaintext] = authModelSession{home: home, name: name}
				liveOrder = append(liveOrder, tok.Plaintext)
			},
			"resolve": func(t *rapid.T) {
				if len(liveOrder) == 0 {
					t.Skip("no live session")
				}
				tok := rapid.SampledFrom(liveOrder).Draw(t, "token")
				got, err := svc.ResolveSession(ctx, tok)
				if err != nil {
					t.Fatalf("ResolveSession(live token): %v", err)
				}
				want := live[tok]
				if got.Home != want.home || got.MemberName != want.name {
					t.Fatalf("ResolveSession = home %d name %q, want home %d name %q", got.Home, got.MemberName, want.home, want.name)
				}
			},
			"revoke": func(t *rapid.T) {
				if len(liveOrder) == 0 {
					t.Skip("no live session")
				}
				tok := rapid.SampledFrom(liveOrder).Draw(t, "token")
				if err := svc.RevokeSession(ctx, tok); err != nil {
					t.Fatalf("RevokeSession: %v", err)
				}
				removeLive(tok)
				revoked = append(revoked, tok)
			},
			"revokeAgain": func(t *rapid.T) {
				if len(revoked) == 0 {
					t.Skip("nothing revoked yet")
				}
				tok := rapid.SampledFrom(revoked).Draw(t, "token")
				if err := svc.RevokeSession(ctx, tok); err != nil {
					t.Fatalf("RevokeSession(already revoked) should be a no-op, got %v", err)
				}
			},
			"resolveUnknown": func(t *rapid.T) {
				tok := rapid.StringMatching(`[A-Za-z0-9_-]{0,43}`).Draw(t, "token")
				if _, isLive := live[tok]; isLive {
					t.Skip("drew a live token")
				}
				if _, err := svc.ResolveSession(ctx, tok); !errors.Is(err, ErrSessionInvalid) {
					t.Fatalf("ResolveSession(unknown %q) err = %v, want ErrSessionInvalid", tok, err)
				}
			},
			"": func(t *rapid.T) {
				for tok, want := range live {
					got, err := svc.ResolveSession(ctx, tok)
					if err != nil {
						t.Fatalf("live session for home %d no longer resolves: %v", want.home, err)
					}
					if got.Home != want.home || got.MemberName != want.name {
						t.Fatalf("live session resolved to home %d name %q, want home %d name %q", got.Home, got.MemberName, want.home, want.name)
					}
					if _, ok := fs.rows[hex.EncodeToString(hashToken(tok))]; !ok {
						t.Fatalf("live session is not stored under its token hash")
					}
					if _, ok := fs.rows[tok]; ok {
						t.Fatalf("plaintext token used as a store key")
					}
				}
				for _, tok := range revoked {
					if _, err := svc.ResolveSession(ctx, tok); !errors.Is(err, ErrSessionInvalid) {
						t.Fatalf("revoked token resolved (err = %v), want ErrSessionInvalid", err)
					}
				}
				if len(fs.rows) != len(live) {
					t.Fatalf("store holds %d rows, want %d live sessions", len(fs.rows), len(live))
				}
			},
		})
	})
}
