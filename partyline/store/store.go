// Package store defines the persistence boundary for Party Line as a set of
// INTERFACES. The sqlc-backed (Postgres) and SQLite implementations live
// elsewhere and are constructed in cmd/server/main.go, then injected inward
// into the services.
//
// Onion rule: store is an inner layer. It may depend on models, but it MUST NOT
// import partyline/services or the server package. Dependencies point inward.
package store

import (
	"context"
	"time"

	"github.com/odannyc/partyline/partyline/models"
)

// HomeStore persists homes and their shared house key hash.
type HomeStore interface {
	// CreateHome inserts a new home row with the application-supplied,
	// randomly-allocated home number and key hash (PR-2). The caller generates
	// the number; this persists it. A collision with an existing number is
	// reported as ErrHomeNumberTaken so the service can regenerate and retry.
	// name is the already-validated display name; "" stores no name (PR-G7).
	CreateHome(ctx context.Context, number models.HomeNumber, name string, keyHash []byte) error
	// GetHome returns the home for the given number, or ErrNotFound.
	GetHome(ctx context.Context, number models.HomeNumber) (models.Home, error)
	// RenameHome sets the home's display name (PR-H4). name is already
	// validated. ErrNotFound when the home does not exist.
	RenameHome(ctx context.Context, number models.HomeNumber, name string) error
	// RekeyHome replaces the home's key hash and deletes every auth session of
	// the home whose token hash is not keepTokenHash, in ONE transaction
	// (PR-H4): either the key changes and the other browsers are logged out,
	// or nothing changes. ErrNotFound when the home does not exist.
	RekeyHome(ctx context.Context, number models.HomeNumber, keyHash, keepTokenHash []byte) error
}

// MemberStore persists member identities scoped to a home.
type MemberStore interface {
	// UpsertMember returns the existing member for (home, name) or creates one.
	UpsertMember(ctx context.Context, home models.HomeNumber, name string) (models.Member, error)
	// ListMembers returns all members known for a home.
	ListMembers(ctx context.Context, home models.HomeNumber) ([]models.Member, error)
}

// PhonebookStore persists per-home phonebook contacts. Every method is scoped
// by home_number so one home's phonebook is never visible or mutable from
// another: the phonebook is per-home, not a global directory.
type PhonebookStore interface {
	// AddContact saves a new contact for the owning home and returns the stored
	// row (with its server-allocated id). The caller validates the target
	// number before calling.
	AddContact(ctx context.Context, home models.HomeNumber, name string, number models.HomeNumber) (models.Contact, error)
	// ListContacts returns every contact saved by a home (newest first).
	ListContacts(ctx context.Context, home models.HomeNumber) ([]models.Contact, error)
	// UpdateContact edits an existing contact in place, matching on both id and
	// home so a home can only edit its own contacts. It returns ErrNotFound when
	// no contact with that id belongs to the home.
	UpdateContact(ctx context.Context, home models.HomeNumber, id string, name string, number models.HomeNumber) (models.Contact, error)
	// DeleteContact removes a contact, matching on both id and home so a home
	// can only delete its own contacts. It returns ErrNotFound when nothing
	// matched.
	DeleteContact(ctx context.Context, home models.HomeNumber, id string) error
}

// LineStore persists the single line row per home.
type LineStore interface {
	GetLine(ctx context.Context, home models.HomeNumber) (models.Line, error)
	SaveLine(ctx context.Context, line models.Line) error
	// ListNonIdleLines returns every line whose state is not Idle (Dialing,
	// Ringing, Active, Busy), ordered by home number. The call liveness sweep
	// (PR-E7) walks these to end calls nobody is on anymore. A home that has
	// never written a line has no row and is therefore never listed.
	ListNonIdleLines(ctx context.Context) ([]models.Line, error)
}

// GreetingStore persists answering-machine greeting metadata (one per home).
type GreetingStore interface {
	SaveGreeting(ctx context.Context, g models.Greeting) (models.Greeting, error)
	GetGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, error)
	// DeleteGreeting removes a home's greeting and returns the removed row so
	// the caller can delete its audio file. ErrNotFound when the home has none.
	DeleteGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, error)
}

// MessageStore persists answering-machine inbox messages. Every read/mutate is
// scoped by home_number so one home can never reach another's inbox. The
// message-waiting indicator is derived from CountUnplayed: it is set while that
// count is > 0 and cleared when it reaches 0.
type MessageStore interface {
	AddMessage(ctx context.Context, m models.Message) (models.Message, error)
	ListMessages(ctx context.Context, home models.HomeNumber) ([]models.Message, error)
	GetMessage(ctx context.Context, home models.HomeNumber, id string) (models.Message, error)
	// MarkPlayed flags a message played (matched on both id and home) and
	// returns the updated row. It returns ErrNotFound when no message with that
	// id belongs to the home.
	MarkPlayed(ctx context.Context, home models.HomeNumber, id string) (models.Message, error)
	DeleteMessage(ctx context.Context, home models.HomeNumber, id string) error
	// CountUnplayed returns how many of a home's messages are still unplayed.
	// The message-waiting indicator is set while this is > 0 and cleared at 0.
	CountUnplayed(ctx context.Context, home models.HomeNumber) (int, error)
}

// SessionStore persists live WebSocket sessions, from which presence ("who's
// home") is derived. A member is present in a home iff at least one of their
// sessions has a heartbeat newer than the presence cutoff; the reaper deletes
// stale rows. Everything is addressed by conn_id (the hub's per-connection key)
// or scoped by home so presence never leaks across homes.
type SessionStore interface {
	// UpsertSession registers (or refreshes) the session for a connection. A
	// reconnect under the same conn resolves to the same row and refreshes its
	// heartbeat rather than duplicating it.
	UpsertSession(ctx context.Context, home models.HomeNumber, member models.MemberID, conn string) (models.Session, error)
	// TouchSession bumps a connection's heartbeat to now. It returns
	// ErrNotFound when the conn has no live session (already reaped/gone).
	TouchSession(ctx context.Context, conn string) (models.Session, error)
	// DeleteSession removes a connection's session on disconnect and returns
	// the deleted row (so the caller knows which home to rebroadcast). It
	// returns ErrNotFound when there was nothing to remove.
	DeleteSession(ctx context.Context, conn string) (models.Session, error)
	// ReapStaleSessions deletes every session whose heartbeat is older than
	// cutoff and returns the deleted rows, so the caller can rebroadcast the
	// affected homes.
	ReapStaleSessions(ctx context.Context, cutoff time.Time) ([]models.Session, error)
	// ListPresentMembers returns the DISTINCT members of a home with at least
	// one session whose heartbeat is >= cutoff: the live "who's home" set.
	ListPresentMembers(ctx context.Context, home models.HomeNumber, cutoff time.Time) ([]models.Member, error)
}

// AuthSessionStore persists authenticated Home Sessions (Requirement 18): the
// durable login token a browser presents to stay logged in to a Home across
// reloads. It is DISTINCT from SessionStore (which tracks live WebSocket
// connections for presence). AUTHENTICATION is Home-scoped; the member name
// carried on a session is remembered, non-authenticating convenience data.
//
// Only the SHA-256 hash of the opaque token is stored, so every method
// addresses a session by its token hash — the plaintext token is never
// persisted. Each InsertAuthSession creates an INDEPENDENT row, so two browsers
// on the same home hold two separate sessions and revoking/expiring one never
// affects the other (Requirement 18.9).
type AuthSessionStore interface {
	// InsertAuthSession persists a new session for home with the given token
	// hash, remembered member name (may be ""), and absolute expiry, returning
	// the stored AuthSession (home, name, expiry). Each call inserts an
	// independent row.
	InsertAuthSession(ctx context.Context, home models.HomeNumber, memberName string, tokenHash []byte, expiresAt time.Time) (models.AuthSession, error)
	// GetAuthSessionByHash looks up a session by its token hash, returning the
	// resolved AuthSession (home, remembered name, expiry). It returns
	// ErrNotFound when no row matches the hash (unknown or revoked token). The
	// caller is responsible for the expiry check and opportunistic cleanup.
	GetAuthSessionByHash(ctx context.Context, tokenHash []byte) (models.AuthSession, error)
	// UpdateAuthSessionNameByHash updates the remembered member name on the one
	// session matched by token hash, returning the updated AuthSession. It
	// returns ErrNotFound when no row matches; it never touches other sessions.
	UpdateAuthSessionNameByHash(ctx context.Context, tokenHash []byte, memberName string) (models.AuthSession, error)
	// DeleteAuthSessionByHash removes the session matched by token hash (Leave
	// Home / logout and opportunistic expiry cleanup). Deleting a missing hash
	// is a no-op (idempotent) and never affects other sessions of the same home.
	DeleteAuthSessionByHash(ctx context.Context, tokenHash []byte) error
}

// Store aggregates every persistence capability. A single concrete value
// (Postgres- or SQLite-backed) satisfies this and is injected into the
// services from the composition root.
type Store interface {
	HomeStore
	MemberStore
	PhonebookStore
	LineStore
	GreetingStore
	MessageStore
	SessionStore
	AuthSessionStore
}
