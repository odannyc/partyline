// Package postgres contains the sqlc-backed implementation of the
// partyline/store interfaces. It is an OUTER-edge adapter: it depends on the
// store interfaces and models (inner layers) and on the generated sqlc code,
// but nothing in the domain depends on it. The concrete value is constructed in
// cmd/server/main.go and injected inward as a store.Store.
//
// At this task (1.2) only the Home registry is implemented against the homes
// IDENTITY column; the remaining store methods return errNotReady until their
// owning tasks land. This keeps dependency injection working end-to-end while
// the system is built incrementally.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
	"github.com/odannyc/partyline/partyline/store/postgres/sqlcgen"
)

// Store is the sqlc/pgx-backed persistence implementation. It satisfies
// store.Store so it can be injected wherever the aggregate interface is needed.
type Store struct {
	pool *pgxpool.Pool
	q    *sqlcgen.Queries
}

// Compile-time assertion that Store satisfies the aggregate store interface.
var _ store.Store = (*Store)(nil)

// New opens a pgx connection pool against databaseURL and returns a Store ready
// to serve queries. The caller owns the returned Store and MUST call Close.
func New(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store/postgres: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store/postgres: ping: %w", err)
	}
	return &Store{pool: pool, q: sqlcgen.New(pool)}, nil
}

// Close releases the underlying connection pool.
func (s *Store) Close() {
	if s.pool != nil {
		s.pool.Close()
	}
}

// Pool exposes the underlying pgx connection pool to the composition root. It
// exists for bootstrap-only concerns that intentionally bypass the store
// interfaces — specifically seeding the fixed demo homes directly with their
// pinned numbers. Domain and service code must NOT use this; they depend on the
// store interfaces, not the concrete *Store.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// --- HomeStore (task 1.2) ---

// CreateHome inserts a new home row with the application-supplied, randomly-
// allocated home number (PR-2). A duplicate-number insert trips the primary
// key's UNIQUE constraint; that unique_violation (SQLSTATE 23505) is translated
// into store.ErrHomeNumberTaken so the HomeService regenerates and retries. Any
// other failure is wrapped and surfaced. An empty name is stored as SQL NULL
// (an unnamed home, PR-G7).
func (s *Store) CreateHome(ctx context.Context, number models.HomeNumber, name string, keyHash []byte) error {
	err := s.q.CreateHome(ctx, sqlcgen.CreateHomeParams{
		HomeNumber: int32(number),
		KeyHash:    keyHash,
		Name:       pgtype.Text{String: name, Valid: name != ""},
	})
	if err != nil {
		// SQLSTATE 23505 is unique_violation: the random number collided with an
		// existing home. Surface the distinct sentinel so the service retries.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return store.ErrHomeNumberTaken
		}
		return fmt.Errorf("store/postgres: create home: %w", err)
	}
	return nil
}

// GetHome returns the home for the given number, translating a missing row into
// the domain-level store.ErrNotFound.
func (s *Store) GetHome(ctx context.Context, number models.HomeNumber) (models.Home, error) {
	row, err := s.q.GetHome(ctx, int32(number))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Home{}, store.ErrNotFound
		}
		return models.Home{}, fmt.Errorf("store/postgres: get home: %w", err)
	}
	return models.Home{
		Number:    models.HomeNumber(row.HomeNumber),
		Name:      row.Name.String, // "" when NULL (unnamed / pre-PR-G7 home)
		KeyHash:   row.KeyHash,
		CreatedAt: row.CreatedAt.Time,
	}, nil
}

// RenameHome sets a home's display name (PR-H4), translating "no row updated"
// into store.ErrNotFound.
func (s *Store) RenameHome(ctx context.Context, number models.HomeNumber, name string) error {
	n, err := s.q.RenameHome(ctx, sqlcgen.RenameHomeParams{
		HomeNumber: int32(number),
		Name:       pgtype.Text{String: name, Valid: name != ""},
	})
	if err != nil {
		return fmt.Errorf("store/postgres: rename home: %w", err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// RekeyHome replaces a home's key hash and revokes every other auth session
// of the home in one transaction (PR-H4). An unknown home rolls back and
// returns store.ErrNotFound, so no session is touched.
func (s *Store) RekeyHome(ctx context.Context, number models.HomeNumber, keyHash, keepTokenHash []byte) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store/postgres: rekey home: begin: %w", err)
	}
	// Rollback after a successful Commit is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := s.q.WithTx(tx)
	n, err := q.UpdateHomeKeyHash(ctx, sqlcgen.UpdateHomeKeyHashParams{
		HomeNumber: int32(number),
		KeyHash:    keyHash,
	})
	if err != nil {
		return fmt.Errorf("store/postgres: rekey home: update key: %w", err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	if err := q.DeleteAuthSessionsForHomeExcept(ctx, sqlcgen.DeleteAuthSessionsForHomeExceptParams{
		HomeNumber: int32(number),
		TokenHash:  keepTokenHash,
	}); err != nil {
		return fmt.Errorf("store/postgres: rekey home: revoke sessions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store/postgres: rekey home: commit: %w", err)
	}
	return nil
}

// --- MemberStore (task 3.1) ---

// UpsertMember resolves the member identity for (home, name). The pair is the
// identity key: a returning name maps back to its existing row, a fresh name
// creates one. The caller (HomeService) is responsible for rejecting empty
// names before reaching here.
func (s *Store) UpsertMember(ctx context.Context, home models.HomeNumber, name string) (models.Member, error) {
	row, err := s.q.UpsertMember(ctx, sqlcgen.UpsertMemberParams{
		HomeNumber: int32(home),
		Name:       name,
	})
	if err != nil {
		return models.Member{}, fmt.Errorf("store/postgres: upsert member: %w", err)
	}
	return memberFromRow(row), nil
}

// ListMembers returns every member known for a home (most-recently-seen first).
func (s *Store) ListMembers(ctx context.Context, home models.HomeNumber) ([]models.Member, error) {
	rows, err := s.q.ListMembers(ctx, int32(home))
	if err != nil {
		return nil, fmt.Errorf("store/postgres: list members: %w", err)
	}
	members := make([]models.Member, 0, len(rows))
	for _, row := range rows {
		members = append(members, memberFromRow(row))
	}
	return members, nil
}

// memberFromRow maps a generated sqlc Member row to the domain model,
// rendering the UUID primary key as the canonical string MemberID.
func memberFromRow(row sqlcgen.Member) models.Member {
	return models.Member{
		ID:         models.MemberID(uuidString(row.ID)),
		Home:       models.HomeNumber(row.HomeNumber),
		Name:       row.Name,
		LastSeenAt: row.LastSeenAt.Time,
	}
}

// uuidString renders a pgtype.UUID in canonical 8-4-4-4-12 hyphenated form. An
// unset UUID renders as the empty string.
func uuidString(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	b := u.Bytes
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// parseUUID parses a canonical hyphenated UUID string into a pgtype.UUID for
// use as a query parameter. It is the inverse of uuidString and accepts the
// exact form uuidString produces (what the services pass back as a MemberID).
func parseUUID(s string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		return pgtype.UUID{}, err
	}
	return u, nil
}

// --- SessionStore (task 3.2) ---

// UpsertSession registers or refreshes a connection's live session. The member
// id arrives as the canonical UUID string the MemberStore minted; it is parsed
// back into a pgtype.UUID for the insert.
func (s *Store) UpsertSession(ctx context.Context, home models.HomeNumber, member models.MemberID, conn string) (models.Session, error) {
	memberID, err := parseUUID(string(member))
	if err != nil {
		return models.Session{}, fmt.Errorf("store/postgres: upsert session: parse member id: %w", err)
	}
	row, err := s.q.UpsertSession(ctx, sqlcgen.UpsertSessionParams{
		MemberID:   memberID,
		HomeNumber: int32(home),
		ConnID:     conn,
	})
	if err != nil {
		return models.Session{}, fmt.Errorf("store/postgres: upsert session: %w", err)
	}
	return sessionFromRow(row), nil
}

// TouchSession bumps a connection's heartbeat, translating a missing row into
// store.ErrNotFound (the conn was already reaped or never registered).
func (s *Store) TouchSession(ctx context.Context, conn string) (models.Session, error) {
	row, err := s.q.TouchSession(ctx, conn)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Session{}, store.ErrNotFound
		}
		return models.Session{}, fmt.Errorf("store/postgres: touch session: %w", err)
	}
	return sessionFromRow(row), nil
}

// DeleteSession removes a connection's session on disconnect, translating a
// missing row into store.ErrNotFound.
func (s *Store) DeleteSession(ctx context.Context, conn string) (models.Session, error) {
	row, err := s.q.DeleteSession(ctx, conn)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Session{}, store.ErrNotFound
		}
		return models.Session{}, fmt.Errorf("store/postgres: delete session: %w", err)
	}
	return sessionFromRow(row), nil
}

// ReapStaleSessions deletes and returns every session with a heartbeat older
// than cutoff.
func (s *Store) ReapStaleSessions(ctx context.Context, cutoff time.Time) ([]models.Session, error) {
	rows, err := s.q.ReapStaleSessions(ctx, timestamptz(cutoff))
	if err != nil {
		return nil, fmt.Errorf("store/postgres: reap sessions: %w", err)
	}
	sessions := make([]models.Session, 0, len(rows))
	for _, row := range rows {
		sessions = append(sessions, sessionFromRow(row))
	}
	return sessions, nil
}

// ListPresentMembers returns the distinct members of a home with a session
// whose heartbeat is at or after cutoff.
func (s *Store) ListPresentMembers(ctx context.Context, home models.HomeNumber, cutoff time.Time) ([]models.Member, error) {
	rows, err := s.q.ListPresentMembers(ctx, sqlcgen.ListPresentMembersParams{
		HomeNumber:      int32(home),
		LastHeartbeatAt: timestamptz(cutoff),
	})
	if err != nil {
		return nil, fmt.Errorf("store/postgres: list present members: %w", err)
	}
	members := make([]models.Member, 0, len(rows))
	for _, row := range rows {
		members = append(members, memberFromRow(row))
	}
	return members, nil
}

// sessionFromRow maps a generated sqlc Session row to the domain model.
func sessionFromRow(row sqlcgen.Session) models.Session {
	return models.Session{
		ID:              uuidString(row.ID),
		Member:          models.MemberID(uuidString(row.MemberID)),
		Home:            models.HomeNumber(row.HomeNumber),
		ConnID:          row.ConnID,
		ConnectedAt:     row.ConnectedAt.Time,
		LastHeartbeatAt: row.LastHeartbeatAt.Time,
	}
}

// timestamptz wraps a time.Time as a valid pgtype.Timestamptz query parameter.
func timestamptz(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

// --- PhonebookStore (task 4.2) ---

// AddContact saves a new contact for the owning home. The service validates the
// target number before calling; the returned row carries the generated id used
// for later edit/delete.
func (s *Store) AddContact(ctx context.Context, home models.HomeNumber, name string, number models.HomeNumber) (models.Contact, error) {
	row, err := s.q.AddContact(ctx, sqlcgen.AddContactParams{
		HomeNumber: int32(home),
		Name:       name,
		Number:     int32(number),
	})
	if err != nil {
		return models.Contact{}, fmt.Errorf("store/postgres: add contact: %w", err)
	}
	return models.Contact{
		ID:     uuidString(row.ID),
		Home:   models.HomeNumber(row.HomeNumber),
		Name:   row.Name,
		Number: models.HomeNumber(row.Number),
	}, nil
}

// ListContacts returns every contact saved by a home (newest first). The query
// filters by home_number, so one home can never read another's phonebook.
func (s *Store) ListContacts(ctx context.Context, home models.HomeNumber) ([]models.Contact, error) {
	rows, err := s.q.ListContacts(ctx, int32(home))
	if err != nil {
		return nil, fmt.Errorf("store/postgres: list contacts: %w", err)
	}
	contacts := make([]models.Contact, 0, len(rows))
	for _, row := range rows {
		contacts = append(contacts, models.Contact{
			ID:     uuidString(row.ID),
			Home:   models.HomeNumber(row.HomeNumber),
			Name:   row.Name,
			Number: models.HomeNumber(row.Number),
		})
	}
	return contacts, nil
}

// UpdateContact edits an existing contact in place. It matches on both id and
// home so a home can only edit its own contacts; a missing/foreign row maps to
// store.ErrNotFound.
func (s *Store) UpdateContact(ctx context.Context, home models.HomeNumber, id string, name string, number models.HomeNumber) (models.Contact, error) {
	contactID, err := parseUUID(id)
	if err != nil {
		// A malformed id can never match a stored row; treat it as not found so
		// the service returns the same contact-not-found result.
		return models.Contact{}, store.ErrNotFound
	}
	row, err := s.q.UpdateContact(ctx, sqlcgen.UpdateContactParams{
		ID:         contactID,
		HomeNumber: int32(home),
		Name:       name,
		Number:     int32(number),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Contact{}, store.ErrNotFound
		}
		return models.Contact{}, fmt.Errorf("store/postgres: update contact: %w", err)
	}
	return models.Contact{
		ID:     uuidString(row.ID),
		Home:   models.HomeNumber(row.HomeNumber),
		Name:   row.Name,
		Number: models.HomeNumber(row.Number),
	}, nil
}

// DeleteContact removes a contact. It matches on both id and home so a home can
// only delete its own contacts; a missing/foreign row maps to store.ErrNotFound.
func (s *Store) DeleteContact(ctx context.Context, home models.HomeNumber, id string) error {
	contactID, err := parseUUID(id)
	if err != nil {
		return store.ErrNotFound
	}
	if _, err := s.q.DeleteContact(ctx, sqlcgen.DeleteContactParams{
		ID:         contactID,
		HomeNumber: int32(home),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		return fmt.Errorf("store/postgres: delete contact: %w", err)
	}
	return nil
}

// --- LineStore (task 4.3) ---

// GetLine returns a home's single line row, translating a missing row into
// store.ErrNotFound. The service treats not-found as an Idle line: a home that
// has never placed or received a call has a free line without needing a row to
// be pre-seeded.
func (s *Store) GetLine(ctx context.Context, home models.HomeNumber) (models.Line, error) {
	row, err := s.q.GetLine(ctx, int32(home))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Line{}, store.ErrNotFound
		}
		return models.Line{}, fmt.Errorf("store/postgres: get line: %w", err)
	}
	return lineFromRow(row), nil
}

// SaveLine upserts a home's single line row (one row per home, keyed by
// home_number). A nil PeerHome is persisted as SQL NULL and an empty RoomName
// as the empty string, matching the free/busy line shape.
func (s *Store) SaveLine(ctx context.Context, line models.Line) error {
	var peer pgtype.Int4
	if line.PeerHome != nil {
		peer = pgtype.Int4{Int32: int32(*line.PeerHome), Valid: true}
	}
	if err := s.q.SaveLine(ctx, sqlcgen.SaveLineParams{
		HomeNumber: int32(line.Home),
		State:      string(line.State),
		PeerHome:   peer,
		RoomName:   line.RoomName,
	}); err != nil {
		return fmt.Errorf("store/postgres: save line: %w", err)
	}
	return nil
}

// ListNonIdleLines returns every line that is not Idle, ordered by home number,
// for the call liveness sweep (PR-E7).
func (s *Store) ListNonIdleLines(ctx context.Context) ([]models.Line, error) {
	rows, err := s.q.ListNonIdleLines(ctx)
	if err != nil {
		return nil, fmt.Errorf("store/postgres: list non-idle lines: %w", err)
	}
	out := make([]models.Line, 0, len(rows))
	for _, row := range rows {
		out = append(out, lineFromRow(row))
	}
	return out, nil
}

// lineFromRow maps a generated sqlc Line row to the domain model, rendering a
// NULL peer_home as a nil pointer.
func lineFromRow(row sqlcgen.Line) models.Line {
	line := models.Line{
		Home:      models.HomeNumber(row.HomeNumber),
		State:     models.LineState(row.State),
		RoomName:  row.RoomName,
		UpdatedAt: row.UpdatedAt.Time,
	}
	if row.PeerHome.Valid {
		peer := models.HomeNumber(row.PeerHome.Int32)
		line.PeerHome = &peer
	}
	return line
}

// --- GreetingStore (task 8.1) ---

// SaveGreeting upserts a home's single greeting. home_number is the table's
// primary key, so a home that already has a greeting has its row replaced in
// place rather than gaining a second — exactly one active greeting per home
// (Req 13.2, 13.3). The caller (MachineService) has already validated the clip
// and written the audio to the storage volume; only the metadata is persisted
// here. The returned row carries the server-allocated id and timestamp.
func (s *Store) SaveGreeting(ctx context.Context, g models.Greeting) (models.Greeting, error) {
	row, err := s.q.SaveGreeting(ctx, sqlcgen.SaveGreetingParams{
		HomeNumber:  int32(g.Home),
		StoragePath: g.StoragePath,
		ContentType: g.ContentType,
	})
	if err != nil {
		return models.Greeting{}, fmt.Errorf("store/postgres: save greeting: %w", err)
	}
	return greetingFromRow(row), nil
}

// GetGreeting returns a home's active greeting, translating a missing row into
// store.ErrNotFound (the home has never recorded a greeting).
func (s *Store) GetGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, error) {
	row, err := s.q.GetGreeting(ctx, int32(home))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Greeting{}, store.ErrNotFound
		}
		return models.Greeting{}, fmt.Errorf("store/postgres: get greeting: %w", err)
	}
	return greetingFromRow(row), nil
}

// DeleteGreeting removes a home's greeting row and returns it so the caller
// can remove the audio file; a home with no greeting maps to store.ErrNotFound
// (PR-H1).
func (s *Store) DeleteGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, error) {
	row, err := s.q.DeleteGreeting(ctx, int32(home))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Greeting{}, store.ErrNotFound
		}
		return models.Greeting{}, fmt.Errorf("store/postgres: delete greeting: %w", err)
	}
	return greetingFromRow(row), nil
}

// greetingFromRow maps a generated sqlc Greeting row to the domain model.
func greetingFromRow(row sqlcgen.Greeting) models.Greeting {
	return models.Greeting{
		ID:          uuidString(row.ID),
		Home:        models.HomeNumber(row.HomeNumber),
		StoragePath: row.StoragePath,
		ContentType: row.ContentType,
		CreatedAt:   row.CreatedAt.Time,
	}
}

// --- MessageStore (task 8.2 / 8.3) ---

// AddMessage inserts exactly one recorded message into a home's inbox (the
// ring-out capture path, Req 14.4). A nil FromHome is persisted as SQL NULL
// (origin unknown/withheld); the row is written unplayed so it immediately
// counts toward the message-waiting indicator. The returned Message carries the
// server-allocated id and timestamp. The list/play/delete reads over this table
// land in task 8.3.
func (s *Store) AddMessage(ctx context.Context, m models.Message) (models.Message, error) {
	var from pgtype.Int4
	if m.FromHome != nil {
		from = pgtype.Int4{Int32: int32(*m.FromHome), Valid: true}
	}
	row, err := s.q.AddMessage(ctx, sqlcgen.AddMessageParams{
		HomeNumber:  int32(m.Home),
		FromHome:    from,
		StoragePath: m.StoragePath,
		Played:      m.Played,
	})
	if err != nil {
		return models.Message{}, fmt.Errorf("store/postgres: add message: %w", err)
	}
	return messageFromRow(row), nil
}

// ListMessages returns a home's inbox newest-first. The query filters by
// home_number so one home can never read another's messages (Req 15.1).
func (s *Store) ListMessages(ctx context.Context, home models.HomeNumber) ([]models.Message, error) {
	rows, err := s.q.ListMessages(ctx, int32(home))
	if err != nil {
		return nil, fmt.Errorf("store/postgres: list messages: %w", err)
	}
	messages := make([]models.Message, 0, len(rows))
	for _, row := range rows {
		messages = append(messages, messageFromRow(row))
	}
	return messages, nil
}

// GetMessage returns a single message matched on BOTH id and home so a home can
// only reach its own; a malformed id or missing/foreign row maps to
// store.ErrNotFound.
func (s *Store) GetMessage(ctx context.Context, home models.HomeNumber, id string) (models.Message, error) {
	msgID, err := parseUUID(id)
	if err != nil {
		return models.Message{}, store.ErrNotFound
	}
	row, err := s.q.GetMessage(ctx, sqlcgen.GetMessageParams{
		ID:         msgID,
		HomeNumber: int32(home),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Message{}, store.ErrNotFound
		}
		return models.Message{}, fmt.Errorf("store/postgres: get message: %w", err)
	}
	return messageFromRow(row), nil
}

// MarkPlayed flags a message played, matched on BOTH id and home so a home can
// only mark its own; a malformed id or missing/foreign row maps to
// store.ErrNotFound. Marking a message played is what lets the message-waiting
// indicator clear once every message has been played (Req 15.5).
func (s *Store) MarkPlayed(ctx context.Context, home models.HomeNumber, id string) (models.Message, error) {
	msgID, err := parseUUID(id)
	if err != nil {
		return models.Message{}, store.ErrNotFound
	}
	row, err := s.q.MarkMessagePlayed(ctx, sqlcgen.MarkMessagePlayedParams{
		ID:         msgID,
		HomeNumber: int32(home),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Message{}, store.ErrNotFound
		}
		return models.Message{}, fmt.Errorf("store/postgres: mark message played: %w", err)
	}
	return messageFromRow(row), nil
}

// DeleteMessage removes a message matched on BOTH id and home so a home can only
// delete its own; a malformed id or missing/foreign row maps to
// store.ErrNotFound.
func (s *Store) DeleteMessage(ctx context.Context, home models.HomeNumber, id string) error {
	msgID, err := parseUUID(id)
	if err != nil {
		return store.ErrNotFound
	}
	if _, err := s.q.DeleteMessage(ctx, sqlcgen.DeleteMessageParams{
		ID:         msgID,
		HomeNumber: int32(home),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		return fmt.Errorf("store/postgres: delete message: %w", err)
	}
	return nil
}

// CountUnplayed returns how many of a home's messages are still unplayed. The
// message-waiting indicator is set while this is > 0 (Req 15.4) and cleared at
// 0 (Req 15.5).
func (s *Store) CountUnplayed(ctx context.Context, home models.HomeNumber) (int, error) {
	n, err := s.q.CountUnplayedMessages(ctx, int32(home))
	if err != nil {
		return 0, fmt.Errorf("store/postgres: count unplayed messages: %w", err)
	}
	return int(n), nil
}

// --- AuthSessionStore (task 9.1) ---

// InsertAuthSession persists a new authenticated Home Session (Req 18.1, 18.2).
// Only the token hash is stored; the plaintext never reaches this layer. An
// empty member name is persisted as SQL NULL (remembered convenience data the
// member has not set yet). Each call inserts an INDEPENDENT row, so two
// browsers on the same home hold two separate sessions (Req 18.9).
func (s *Store) InsertAuthSession(ctx context.Context, home models.HomeNumber, memberName string, tokenHash []byte, expiresAt time.Time) (models.AuthSession, error) {
	row, err := s.q.InsertAuthSession(ctx, sqlcgen.InsertAuthSessionParams{
		HomeNumber: int32(home),
		MemberName: textOrNull(memberName),
		TokenHash:  tokenHash,
		ExpiresAt:  timestamptz(expiresAt),
	})
	if err != nil {
		return models.AuthSession{}, fmt.Errorf("store/postgres: insert auth session: %w", err)
	}
	return authSessionFromRow(row), nil
}

// GetAuthSessionByHash looks up a session by its token hash, translating a
// missing row into store.ErrNotFound (an unknown or revoked token). The service
// performs the expiry check and opportunistic cleanup.
func (s *Store) GetAuthSessionByHash(ctx context.Context, tokenHash []byte) (models.AuthSession, error) {
	row, err := s.q.GetAuthSessionByHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.AuthSession{}, store.ErrNotFound
		}
		return models.AuthSession{}, fmt.Errorf("store/postgres: get auth session: %w", err)
	}
	return authSessionFromRow(row), nil
}

// UpdateAuthSessionNameByHash updates the remembered member name on the one
// session matched by token hash (Req 18.10), translating a missing row into
// store.ErrNotFound. An empty name is stored as SQL NULL. It never touches
// other sessions.
func (s *Store) UpdateAuthSessionNameByHash(ctx context.Context, tokenHash []byte, memberName string) (models.AuthSession, error) {
	row, err := s.q.UpdateAuthSessionNameByHash(ctx, sqlcgen.UpdateAuthSessionNameByHashParams{
		TokenHash:  tokenHash,
		MemberName: textOrNull(memberName),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.AuthSession{}, store.ErrNotFound
		}
		return models.AuthSession{}, fmt.Errorf("store/postgres: update auth session name: %w", err)
	}
	return authSessionFromRow(row), nil
}

// DeleteAuthSessionByHash removes the session matched by token hash (logout or
// expiry cleanup). Deleting a missing hash is a no-op, so revoking an unknown
// token is idempotent and one browser's logout never affects another session
// of the same home (Req 18.6, 18.9).
func (s *Store) DeleteAuthSessionByHash(ctx context.Context, tokenHash []byte) error {
	if err := s.q.DeleteAuthSessionByHash(ctx, tokenHash); err != nil {
		return fmt.Errorf("store/postgres: delete auth session: %w", err)
	}
	return nil
}

// authSessionFromRow maps a generated sqlc AuthSession row to the domain model,
// rendering a NULL member_name as the empty string (remembered convenience data
// the member has not set).
func authSessionFromRow(row sqlcgen.AuthSession) models.AuthSession {
	return models.AuthSession{
		Home:       models.HomeNumber(row.HomeNumber),
		MemberName: row.MemberName.String, // "" when NULL (.Valid == false)
		ExpiresAt:  row.ExpiresAt.Time,
	}
}

// textOrNull wraps a Go string as a pgtype.Text query parameter, mapping the
// empty string to SQL NULL so a not-yet-provided member name is stored as NULL
// rather than an empty string.
func textOrNull(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

// messageFromRow maps a generated sqlc Message row to the domain model,
// rendering a NULL from_home as a nil pointer.
func messageFromRow(row sqlcgen.Message) models.Message {
	msg := models.Message{
		ID:          uuidString(row.ID),
		Home:        models.HomeNumber(row.HomeNumber),
		StoragePath: row.StoragePath,
		Played:      row.Played,
		CreatedAt:   row.CreatedAt.Time,
	}
	if row.FromHome.Valid {
		from := models.HomeNumber(row.FromHome.Int32)
		msg.FromHome = &from
	}
	return msg
}
