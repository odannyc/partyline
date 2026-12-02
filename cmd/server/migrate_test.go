package main

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4/source/iofs"

	"github.com/odannyc/partyline/migrations"
)

// TestEmbeddedMigrationsPresent asserts the backend binary actually carries the
// migration files (the whole point of the embed: a single container boots a
// migrated schema). It checks that every .up.sql has a matching .down.sql and
// that the iofs source accepts the embedded FS — the same source the startup
// migrator builds. A missing or malformed set would otherwise only surface at
// runtime against a live database.
func TestEmbeddedMigrationsPresent(t *testing.T) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}

	ups, downs := 0, 0
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasSuffix(name, ".up.sql"):
			ups++
			down := strings.TrimSuffix(name, ".up.sql") + ".down.sql"
			if _, err := fs.Stat(migrations.FS, down); err != nil {
				t.Errorf("up migration %s has no matching down migration %s", name, down)
			}
		case strings.HasSuffix(name, ".down.sql"):
			downs++
		}
	}

	if ups == 0 {
		t.Fatal("no up migrations embedded; the binary would boot an empty schema")
	}
	if ups != downs {
		t.Errorf("embedded migrations unbalanced: %d up vs %d down", ups, downs)
	}

	// The startup migrator builds its source from this same FS; building it
	// here proves the embedded set is a valid golang-migrate source.
	if _, err := iofs.New(migrations.FS, "."); err != nil {
		t.Fatalf("iofs.New over embedded migrations: %v", err)
	}
}

// TestPgxURL covers the scheme rewrite the migrator uses to select the pgx/v5
// database driver (registered under "pgx5://") from the app's "postgres://"
// connection string, while preserving credentials, host, database, and query
// params, and leaving unrelated schemes untouched.
func TestPgxURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "postgres scheme rewritten preserving dsn",
			in:   "postgres://partyline:partyline@postgres:5432/partyline?sslmode=disable",
			want: "pgx5://partyline:partyline@postgres:5432/partyline?sslmode=disable",
		},
		{
			name: "postgresql scheme rewritten",
			in:   "postgresql://u:p@host:5432/db",
			want: "pgx5://u:p@host:5432/db",
		},
		{
			name: "unrelated scheme left untouched",
			in:   "mysql://u:p@host/db",
			want: "mysql://u:p@host/db",
		},
		{
			name: "no scheme left untouched",
			in:   "not a url",
			want: "not a url",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pgxURL(tt.in); got != tt.want {
				t.Errorf("pgxURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
