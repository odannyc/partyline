package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/odannyc/partyline/partyline/models"
)

// pgSeeder is the pgx-pool-backed seeder used at runtime. It talks to Postgres
// directly from the composition root (NOT through the partyline/store
// interfaces) because pinning the fixed demo numbers is a bootstrap concern
// kept separate from the normal CreateHome path (which allocates random
// numbers). Since home_number is application-supplied now, this is just a plain
// insert guarded by an existence check for idempotency.
type pgSeeder struct {
	pool *pgxpool.Pool
}

// homeExists reports whether a home row with number already exists.
func (p *pgSeeder) homeExists(ctx context.Context, number models.HomeNumber) (bool, error) {
	var exists bool
	err := p.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM homes WHERE home_number = $1)`,
		int32(number),
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("store/postgres: home exists: %w", err)
	}
	return exists, nil
}

// insertDemoHome inserts a demo home with its pinned home_number and key hash.
// home_number is application-supplied now (PR-2: the IDENTITY column is gone),
// so this is a plain INSERT. The existence guard in seedDemoHomes keeps it from
// ever hitting the primary-key conflict on a re-run against a persisted volume.
func (p *pgSeeder) insertDemoHome(ctx context.Context, number models.HomeNumber, keyHash []byte) error {
	_, err := p.pool.Exec(ctx,
		`INSERT INTO homes (home_number, key_hash) VALUES ($1, $2)`,
		int32(number), keyHash,
	)
	if err != nil {
		return fmt.Errorf("store/postgres: insert demo home: %w", err)
	}
	return nil
}
