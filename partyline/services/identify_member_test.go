package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
)

// memberKey is the identity key for a member: the pair (home, name). The store
// treats this pair as unique, so an upsert on a known pair resolves back to the
// same member rather than creating a duplicate.
type memberKey struct {
	home models.HomeNumber
	name string
}

// inMemoryMemberStore is a realistic stand-in for store.MemberStore that mirrors
// the Postgres UNIQUE (home_number, name) upsert semantics: the first time a
// (home, name) pair is seen it allocates a stable id, and any later upsert of
// the same pair returns that same id (a returning member). It is used by the
// IdentifyMember tests to exercise the real service logic end to end.
type inMemoryMemberStore struct {
	mu      sync.Mutex
	byKey   map[memberKey]models.Member
	nextID  int
	failNow bool // when true, UpsertMember returns errUpsert
}

var errUpsert = errors.New("boom: upsert failed")

func newInMemoryMemberStore() *inMemoryMemberStore {
	return &inMemoryMemberStore{byKey: map[memberKey]models.Member{}}
}

func (s *inMemoryMemberStore) UpsertMember(_ context.Context, home models.HomeNumber, name string) (models.Member, error) {
	if s.failNow {
		return models.Member{}, errUpsert
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memberKey{home: home, name: name}
	if existing, ok := s.byKey[k]; ok {
		// Returning member: the (home, name) pair resolves to the same identity.
		return existing, nil
	}
	s.nextID++
	m := models.Member{
		ID:   models.MemberID(fmt.Sprintf("member-%d", s.nextID)),
		Home: home,
		Name: name,
	}
	s.byKey[k] = m
	return m, nil
}

func (s *inMemoryMemberStore) ListMembers(_ context.Context, home models.HomeNumber) ([]models.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []models.Member
	for _, m := range s.byKey {
		if m.Home == home {
			out = append(out, m)
		}
	}
	return out, nil
}

// TestIdentifyMember covers the single-call identity outcomes: a freeform new
// name is accepted and scoped to the home, a name needing trimming is accepted
// and normalized, an empty/whitespace name is rejected with ErrEmptyName, and a
// store failure is surfaced (Req 4.1, 4.3, 4.5).
func TestIdentifyMember(t *testing.T) {
	const home = models.HomeNumber(10001)

	tests := []struct {
		name      string
		input     string
		fail      bool
		wantErr   error
		wantName  string // expected stored/returned name (post-normalization)
		wantEmpty bool   // expect a zero-value Member on error
	}{
		{
			name:     "freeform new name is accepted",
			input:    "Alice",
			wantName: "Alice",
		},
		{
			name:     "name is normalized before identity",
			input:    "  Bob  ",
			wantName: "Bob",
		},
		{
			name:     "name with inner spaces is freeform",
			input:    "Mary Jane",
			wantName: "Mary Jane",
		},
		{
			name:      "empty name is rejected",
			input:     "",
			wantErr:   ErrEmptyName,
			wantEmpty: true,
		},
		{
			name:      "whitespace-only name is rejected",
			input:     "   \t\n ",
			wantErr:   ErrEmptyName,
			wantEmpty: true,
		},
		{
			name:     "exactly 100 characters is accepted (upper bound)",
			input:    strings.Repeat("a", models.MaxMemberNameLen),
			wantName: strings.Repeat("a", models.MaxMemberNameLen),
		},
		{
			name:      "101 characters is rejected as too long",
			input:     strings.Repeat("a", models.MaxMemberNameLen+1),
			wantErr:   ErrNameTooLong,
			wantEmpty: true,
		},
		{
			name:      "store failure is surfaced",
			input:     "Carol",
			fail:      true,
			wantErr:   errUpsert,
			wantEmpty: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := newInMemoryMemberStore()
			ms.failNow = tt.fail
			svc := NewHomeService(newFakeHomeStore(), ms, noopPhonebookStore{})

			got, err := svc.IdentifyMember(context.Background(), home, tt.input)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("IdentifyMember err = %v, want %v", err, tt.wantErr)
				}
				if tt.wantEmpty && got != (models.Member{}) {
					t.Fatalf("IdentifyMember returned %+v on error, want zero Member", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("IdentifyMember unexpected err: %v", err)
			}
			if got.Name != tt.wantName {
				t.Fatalf("member name = %q, want %q", got.Name, tt.wantName)
			}
			if got.Home != home {
				t.Fatalf("member home = %d, want %d (identity must be scoped to the home)", got.Home, home)
			}
			if got.ID == "" {
				t.Fatalf("member ID is empty, want a stable identifier")
			}
		})
	}
}

// TestIdentifyMemberReturningIdentity asserts the core identity rule: within a
// home, the pair (home, name) is the identity key, so re-identifying with the
// same name resolves to the SAME member — even when the input differs only by
// surrounding whitespace — while a different name in the same home is a new
// member and the same name in a different home is a separate identity
// (Req 4.1, 4.2, 4.3).
func TestIdentifyMemberReturningIdentity(t *testing.T) {
	ms := newInMemoryMemberStore()
	svc := NewHomeService(newFakeHomeStore(), ms, noopPhonebookStore{})
	ctx := context.Background()

	const homeA = models.HomeNumber(10001)
	const homeB = models.HomeNumber(10002)

	alice1, err := svc.IdentifyMember(ctx, homeA, "Alice")
	if err != nil {
		t.Fatalf("first identify: %v", err)
	}

	// Re-identifying the same name in the same home (even with extra spaces)
	// returns the same member identity.
	alice2, err := svc.IdentifyMember(ctx, homeA, "  Alice  ")
	if err != nil {
		t.Fatalf("returning identify: %v", err)
	}
	if alice2.ID != alice1.ID {
		t.Fatalf("returning member ID = %q, want same as first %q", alice2.ID, alice1.ID)
	}

	// A different name in the same home is a distinct, new member.
	bob, err := svc.IdentifyMember(ctx, homeA, "Bob")
	if err != nil {
		t.Fatalf("new member identify: %v", err)
	}
	if bob.ID == alice1.ID {
		t.Fatalf("Bob reused Alice's ID %q; different names must be distinct members", bob.ID)
	}

	// The same name in a DIFFERENT home is a separate identity (scoping).
	aliceOtherHome, err := svc.IdentifyMember(ctx, homeB, "Alice")
	if err != nil {
		t.Fatalf("other-home identify: %v", err)
	}
	if aliceOtherHome.ID == alice1.ID {
		t.Fatalf("Alice@homeB reused Alice@homeA ID %q; identity must be scoped per home", aliceOtherHome.ID)
	}
	if aliceOtherHome.Home != homeB {
		t.Fatalf("Alice@homeB home = %d, want %d", aliceOtherHome.Home, homeB)
	}
}
