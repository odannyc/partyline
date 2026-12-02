// Package migrations embeds the golang-migrate SQL files into the backend
// binary so the single `party-line` container is self-sufficient on a fresh
// `docker compose up`: the backend applies every migration at startup, before
// it serves, rather than relying on an external `migrate` CLI step run after
// compose is healthy (the Makefile's historic `make up` flow).
//
// This package sits at the repository root alongside the .sql files because a
// `//go:embed` directive can only reach files in or below its own directory —
// cmd/server cannot embed ../../migrations, so the embed lives here and the
// composition root imports FS to build an iofs migration source.
//
// It intentionally contains no logic beyond exposing the embedded files: the
// migration RUNNER (which opens the database and applies FS) lives at the
// composition root (cmd/server), keeping migration concerns out of the domain,
// services, and store interfaces.
package migrations

import "embed"

// FS holds the embedded up/down migration pairs (0001_*.sql ..). The migration
// runner wraps it with an iofs source. Only *.sql is embedded so stray files in
// this directory (this .go file, editor artifacts) are never treated as
// migrations.
//
//go:embed *.sql
var FS embed.FS
