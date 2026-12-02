package main

import (
	"errors"
	"fmt"
	"log"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"

	"github.com/odannyc/partyline/migrations"
)

// applyMigrations brings the database to the latest schema version using the
// migrations embedded in the binary (see the migrations package). It is run at
// startup BEFORE the server serves so a single `docker compose up` on a fresh
// checkout boots a fully migrated system — no external `migrate` CLI step
// needed. The operation is IDEMPOTENT: when the database is already at the
// latest version, golang-migrate reports migrate.ErrNoChange, which we treat as
// success. This also makes the Makefile's historic post-compose `migrate.up`
// (and the native `make run` flow) a harmless no-op, since both now converge on
// the same embedded migrations.
//
// databaseURL is the same pgx connection string the store uses; golang-migrate
// opens its own short-lived connection through the pgx/v5 driver (hence the
// "pgx5://" scheme rewrite below) and closes it when Close is called.
func applyMigrations(databaseURL string) error {
	src, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("main: open embedded migrations: %w", err)
	}

	// golang-migrate selects its database driver from the URL scheme. The app's
	// connection string uses "postgres://"; the pgx/v5 migrate driver registers
	// under "pgx5://", so swap only the scheme while preserving the rest of the
	// DSN (credentials, host, db, query params like sslmode).
	m, err := migrate.NewWithSourceInstance("iofs", src, pgxURL(databaseURL))
	if err != nil {
		return fmt.Errorf("main: init migrator: %w", err)
	}
	// Close releases the migrator's source + database handles. Err aggregates
	// both close errors; it is not the migration result.
	defer func() {
		if srcErr, dbErr := m.Close(); srcErr != nil || dbErr != nil {
			log.Printf("party-line: migrator close: source=%v database=%v", srcErr, dbErr)
		}
	}()

	if err := m.Up(); err != nil {
		if errors.Is(err, migrate.ErrNoChange) {
			log.Print("party-line: migrations already up to date")
			return nil
		}
		return fmt.Errorf("main: apply migrations: %w", err)
	}
	log.Print("party-line: migrations applied")
	return nil
}

// pgxURL rewrites a "postgres://" / "postgresql://" DSN to the "pgx5://" scheme
// that the golang-migrate pgx/v5 database driver registers under, leaving any
// other scheme (or a DSN without a recognized prefix) untouched so the caller
// gets a clear driver-not-found error rather than a silent rewrite.
func pgxURL(databaseURL string) string {
	switch {
	case hasPrefix(databaseURL, "postgresql://"):
		return "pgx5://" + databaseURL[len("postgresql://"):]
	case hasPrefix(databaseURL, "postgres://"):
		return "pgx5://" + databaseURL[len("postgres://"):]
	default:
		return databaseURL
	}
}

// hasPrefix is a tiny local helper kept free of the strings import churn in
// this file; it reports whether s starts with prefix.
func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// reference the pgx migrate driver package so its init() registers the pgx5://
// scheme. The blank import happens via the named import above; this var keeps
// the dependency explicit for readers and guards against an accidental import
// prune.
var _ = pgx.Postgres{}
