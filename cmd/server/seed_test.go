package main

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/odannyc/partyline/partyline/models"
)

// fakeSeeder is an in-memory seeder double that records every insert, so the
// idempotency logic in seedDemoHomes can be exercised without a live database.
// preExisting seeds the "already present" set; failHomeExists / failInsert let
// a case force an error path.
type fakeSeeder struct {
	present      map[models.HomeNumber][]byte // number -> stored key hash
	inserts      []models.HomeNumber          // every insertDemoHome call, in order
	failExistsAt models.HomeNumber            // non-zero: homeExists errors for this number
	failInsertAt models.HomeNumber            // non-zero: insertDemoHome errors for this number
}

func newFakeSeeder(preExisting ...models.HomeNumber) *fakeSeeder {
	f := &fakeSeeder{present: map[models.HomeNumber][]byte{}}
	for _, n := range preExisting {
		f.present[n] = []byte("pre-existing")
	}
	return f
}

func (f *fakeSeeder) homeExists(_ context.Context, number models.HomeNumber) (bool, error) {
	if f.failExistsAt != 0 && number == f.failExistsAt {
		return false, errors.New("boom: exists")
	}
	_, ok := f.present[number]
	return ok, nil
}

func (f *fakeSeeder) insertDemoHome(_ context.Context, number models.HomeNumber, keyHash []byte) error {
	if f.failInsertAt != 0 && number == f.failInsertAt {
		return errors.New("boom: insert")
	}
	f.present[number] = keyHash
	f.inserts = append(f.inserts, number)
	return nil
}

// TestSeedDemoHomes covers the idempotency and gating behavior of the seeding
// logic: a fresh database seeds every demo home once; a fully-seeded database
// is a pure read that inserts nothing; a partially-seeded database fills only
// the gaps; and a repeated run after a successful seed stays a no-op (the
// restart case).
func TestSeedDemoHomes(t *testing.T) {
	allNumbers := make([]models.HomeNumber, 0, len(demoHomes))
	for _, h := range demoHomes {
		allNumbers = append(allNumbers, h.Number)
	}

	tests := []struct {
		name        string
		preExisting []models.HomeNumber
		wantInserts []models.HomeNumber
	}{
		{
			name:        "fresh database seeds all demo homes",
			preExisting: nil,
			wantInserts: allNumbers,
		},
		{
			name:        "fully seeded database inserts nothing",
			preExisting: allNumbers,
			wantInserts: nil,
		},
		{
			name:        "partially seeded database fills only the gap",
			preExisting: []models.HomeNumber{demoHomes[0].Number},
			wantInserts: []models.HomeNumber{demoHomes[1].Number},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSeeder(tt.preExisting...)
			if err := seedDemoHomes(context.Background(), f); err != nil {
				t.Fatalf("seedDemoHomes() error = %v", err)
			}
			if !equalNumbers(f.inserts, tt.wantInserts) {
				t.Fatalf("inserts = %v, want %v", f.inserts, tt.wantInserts)
			}
		})
	}
}

// TestSeedDemoHomesIsIdempotentAcrossRestarts asserts that running the seed a
// second time against the state the first run produced inserts nothing more —
// the restart-against-a-persisted-volume case (Req 16.6).
func TestSeedDemoHomesIsIdempotentAcrossRestarts(t *testing.T) {
	f := newFakeSeeder()
	if err := seedDemoHomes(context.Background(), f); err != nil {
		t.Fatalf("first seed error = %v", err)
	}
	firstInserts := len(f.inserts)

	if err := seedDemoHomes(context.Background(), f); err != nil {
		t.Fatalf("second seed error = %v", err)
	}
	if len(f.inserts) != firstInserts {
		t.Fatalf("second run added inserts: got %d total, want %d", len(f.inserts), firstInserts)
	}
}

// TestSeedDemoHomesStoresVerifiableKey asserts the key hash the seed stores
// verifies against the demo home's plaintext key, so an operator can actually
// log in with the key logged at startup (the service verifies a login key by
// comparing its canonical string form against the stored bcrypt hash).
func TestSeedDemoHomesStoresVerifiableKey(t *testing.T) {
	f := newFakeSeeder()
	if err := seedDemoHomes(context.Background(), f); err != nil {
		t.Fatalf("seedDemoHomes() error = %v", err)
	}
	for _, h := range demoHomes {
		hash, ok := f.present[h.Number]
		if !ok {
			t.Fatalf("home %d was not seeded", h.Number)
		}
		if err := bcrypt.CompareHashAndPassword(hash, houseKeyBytes(h.Key)); err != nil {
			t.Errorf("home %d: stored hash does not verify against its key: %v", h.Number, err)
		}
	}
}

// TestSeedDemoHomesPropagatesErrors asserts a store failure on either the
// existence check or the insert aborts the seed with a wrapped error rather
// than silently continuing.
func TestSeedDemoHomesPropagatesErrors(t *testing.T) {
	t.Run("homeExists failure", func(t *testing.T) {
		f := newFakeSeeder()
		f.failExistsAt = demoHomes[0].Number
		if err := seedDemoHomes(context.Background(), f); err == nil {
			t.Fatal("expected error, got nil")
		}
	})
	t.Run("insert failure", func(t *testing.T) {
		f := newFakeSeeder()
		f.failInsertAt = demoHomes[0].Number
		if err := seedDemoHomes(context.Background(), f); err == nil {
			t.Fatal("expected error, got nil")
		}
	})
}

// TestFormatKey covers the grouped XXXX-XXXX rendering used in the startup log
// so the logged key matches the frontend's display form.
func TestFormatKey(t *testing.T) {
	tests := []struct {
		key  models.HouseKey
		want string
	}{
		{key: "13A4B82F", want: "13A4-B82F"},
		{key: "C0FFEE42", want: "C0FF-EE42"},
		{key: "00000000", want: "0000-0000"},
		{key: "FFFFFFFF", want: "FFFF-FFFF"},
		// A hyphenated/lowercase input is normalized before grouping.
		{key: "13a4-b82f", want: "13A4-B82F"},
	}
	for _, tt := range tests {
		if got := formatKey(tt.key); got != tt.want {
			t.Errorf("formatKey(%q) = %q, want %q", string(tt.key), got, tt.want)
		}
	}
}

// equalNumbers compares two HomeNumber slices, treating nil and empty as equal.
func equalNumbers(a, b []models.HomeNumber) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
