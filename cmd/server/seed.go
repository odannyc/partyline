package main

import (
	"context"
	"fmt"
	"log"

	"golang.org/x/crypto/bcrypt"

	"github.com/odannyc/partyline/partyline/models"
)

// demoHome describes one fixed demo household seeded at startup (Req 16.6). The
// Number and Key are STABLE constants so the operator can read them from the
// logs and actually log in right after `docker compose up`. Members are left to
// be created through the normal identity step (the "Who are you?" prompt) so
// the seed stays minimal and exercises the real flow; the two homes let a call
// between them be demoed immediately.
type demoHome struct {
	Number models.HomeNumber
	Key    models.HouseKey
}

// demoHomes is the fixed seed set. Two homes so a call between households is
// demonstrable end-to-end. The numbers (10000, 10001) are pinned so the
// operator can read them from the logs and log in immediately. Home Numbers are
// now randomly allocated in the application layer (PR-2), so these two fixed
// numbers are simply two taken values that CreateHome's collision-retry loop
// avoids; no identity-sequence coordination is needed.
var demoHomes = []demoHome{
	{Number: 10000, Key: "13A4B82F"},
	{Number: 10001, Key: "C0FFEE42"},
}

// seeder is the minimal persistence surface seeding needs. The composition root
// satisfies it with the pgx pool; keeping it an interface lets the idempotency
// logic be unit-tested without a live database. It is deliberately NOT part of
// the partyline/store interfaces — seeding is a composition-root/bootstrap
// concern, not a domain capability.
type seeder interface {
	// homeExists reports whether a home with the given number is already
	// persisted. Seeding is gated on this so a restart never duplicates or
	// errors on the fixed demo homes.
	homeExists(ctx context.Context, number models.HomeNumber) (bool, error)
	// insertDemoHome inserts a demo home with its pinned number and key hash.
	// Home Numbers are application-supplied now (no identity column), so this is
	// a plain insert; the existence guard keeps a re-run idempotent.
	insertDemoHome(ctx context.Context, number models.HomeNumber, keyHash []byte) error
}

// seedDemoHomes inserts the fixed demo homes if they are not already present
// and logs each home's number + plaintext key so the operator can log in. It is
// IDEMPOTENT: every home is guarded by an existence check, so running it on
// every boot (including restarts against a persisted volume) neither duplicates
// a home nor errors. The plaintext key is a KNOWN demo constant logged on
// purpose (the whole point is a ready-to-use demo login); real homes still have
// their keys generated and never logged.
func seedDemoHomes(ctx context.Context, s seeder) error {
	for _, h := range demoHomes {
		exists, err := s.homeExists(ctx, h.Number)
		if err != nil {
			return fmt.Errorf("main: seed: check home %d: %w", h.Number, err)
		}
		if exists {
			log.Printf("party-line: demo home %d already seeded", h.Number)
			continue
		}
		keyHash, err := bcrypt.GenerateFromPassword(houseKeyBytes(h.Key), bcrypt.DefaultCost)
		if err != nil {
			return fmt.Errorf("main: seed: hash key for home %d: %w", h.Number, err)
		}
		if err := s.insertDemoHome(ctx, h.Number, keyHash); err != nil {
			return fmt.Errorf("main: seed: insert home %d: %w", h.Number, err)
		}
		log.Printf("party-line: seeded demo home %d / key %s", h.Number, formatKey(h.Key))
	}
	return nil
}

// houseKeyBytes renders a house key as its canonical-string bytes. It mirrors
// the hashing the HomeService uses for real keys so a seeded key verifies at
// login exactly like a generated one (the service hashes the canonical,
// normalized string form).
func houseKeyBytes(key models.HouseKey) []byte {
	return []byte(models.NormalizeHouseKey(string(key)))
}

// formatKey renders a house key for the log in the grouped XXXX-XXXX display
// form the frontend uses, so the logged value matches what the operator types.
func formatKey(key models.HouseKey) string {
	k := models.NormalizeHouseKey(string(key))
	return fmt.Sprintf("%s-%s", k[:4], k[4:])
}
