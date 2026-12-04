package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// Presence tuning defaults. A member is considered present while a session's
// heartbeat is newer than defaultPresenceTimeout; the reaper sweeps for stale
// sessions every defaultReaperInterval. The frontend heartbeats well inside the
// timeout so a healthy connection never flaps.
const (
	defaultPresenceTimeout = 30 * time.Second
	defaultReaperInterval  = 10 * time.Second
)

// PresenceBroadcaster is the narrow port PresenceService needs to push a
// "who's home" update to every present member of a home. The WebSocket hub (in
// the server package) implements it; declaring the interface here, on the
// consumer side, keeps the dependency pointing inward — the outer hub satisfies
// a contract owned by the service layer and the service never imports server.
type PresenceBroadcaster interface {
	// BroadcastWhosHome delivers the current present-members list to every live
	// connection registered for home. Implementations must scope delivery to
	// the single home so presence never leaks across homes.
	BroadcastWhosHome(home models.HomeNumber, members []models.Member)
}

// HangupHook is an optional callback invoked when a member's session ends
// (Leave on disconnect, or the reaper dropping a timed-out session), so the
// call layer can treat the disconnect as a hangup. The composition root wires
// it to CallService.MemberDisconnected via SetHangupHook once the call service
// exists (PR-E6). A nil hook is simply skipped.
type HangupHook func(ctx context.Context, home models.HomeNumber, member models.MemberID)

// PresenceStore is what the presence service persists through: the live
// session store plus the member lookup Join uses to check that a member id
// belongs to the home it joins.
type PresenceStore interface {
	store.SessionStore
	ListMembers(ctx context.Context, home models.HomeNumber) ([]models.Member, error)
}

// presenceService is the default PresenceService implementation. It persists
// sessions through the store (the design's SESSION table), derives presence
// from recent heartbeats, broadcasts "who's home" on every change, and runs a
// periodic reaper that drops timed-out sessions. All reads/writes are scoped to
// a single home so presence and broadcasts never cross homes.
type presenceService struct {
	sessions  PresenceStore
	broadcast PresenceBroadcaster
	onHangup  HangupHook

	timeout        time.Duration
	reaperInterval time.Duration
	now            func() time.Time
}

// PresenceOption customizes a presenceService at construction. Production code
// uses the defaults; tests inject a controllable clock and tuned timeouts to
// drive the reaper deterministically without sleeping.
type PresenceOption func(*presenceService)

// WithPresenceBroadcaster injects the broadcaster used to fan out "who's home".
// It is set from the composition root once the hub exists; a nil broadcaster is
// tolerated (broadcasts are skipped) so the service can be unit-tested in
// isolation.
func WithPresenceBroadcaster(b PresenceBroadcaster) PresenceOption {
	return func(s *presenceService) { s.broadcast = b }
}

// WithHangupHook injects the disconnect-is-a-hangup seam. Defaults to nil.
func WithHangupHook(h HangupHook) PresenceOption {
	return func(s *presenceService) { s.onHangup = h }
}

// WithPresenceTimeout sets how long after its last heartbeat a session is still
// considered present.
func WithPresenceTimeout(d time.Duration) PresenceOption {
	return func(s *presenceService) { s.timeout = d }
}

// WithReaperInterval sets how often the background reaper sweeps for stale
// sessions.
func WithReaperInterval(d time.Duration) PresenceOption {
	return func(s *presenceService) { s.reaperInterval = d }
}

// withClock injects a clock for deterministic tests (unexported: only tests in
// this package use it).
func withClock(now func() time.Time) PresenceOption {
	return func(s *presenceService) { s.now = now }
}

// NewPresenceService constructs a PresenceService over the session store. The
// broadcaster is injected separately (via WithPresenceBroadcaster) because the
// hub that implements it is constructed alongside the service at the
// composition root; until it is set, broadcasts are safely skipped.
func NewPresenceService(sessions PresenceStore, opts ...PresenceOption) PresenceService {
	return newPresenceService(sessions, opts...)
}

// newPresenceService is the concrete constructor returning the unexported type,
// so tests can reach helpers like Reap and SetBroadcaster without a type
// assertion.
func newPresenceService(sessions PresenceStore, opts ...PresenceOption) *presenceService {
	s := &presenceService{
		sessions:       sessions,
		timeout:        defaultPresenceTimeout,
		reaperInterval: defaultReaperInterval,
		now:            time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// SetBroadcaster late-binds the broadcaster. The hub and the service have a
// mutual dependency (the service broadcasts through the hub; the hub drives the
// service on connect/heartbeat/disconnect), so the composition root constructs
// the service first, builds the hub over it, then wires the hub back in here.
func (s *presenceService) SetBroadcaster(b PresenceBroadcaster) {
	s.broadcast = b
}

// SetHangupHook late-binds the disconnect-is-a-hangup hook. The call service
// depends on presence (it rings the present members), so the composition root
// constructs presence first, then the call service, then wires the call
// service's MemberDisconnected back in here. Like SetBroadcaster it must be
// called before the reaper starts and before connections are served.
func (s *presenceService) SetHangupHook(h HangupHook) {
	s.onHangup = h
}

// cutoff is the oldest heartbeat instant still counted as present.
func (s *presenceService) cutoff() time.Time {
	return s.now().Add(-s.timeout)
}

// Join marks a member present by upserting their session for the connection and
// rebroadcasting the home's "who's home" set. onConnect in the design.
//
// A member id that is not a member of home (another home's member, or an
// unknown id) is refused with ErrMemberNotInHome before any session is written.
func (s *presenceService) Join(ctx context.Context, home models.HomeNumber, member models.MemberID, conn ConnID) error {
	members, err := s.sessions.ListMembers(ctx, home)
	if err != nil {
		return fmt.Errorf("partyline/services: join: list members: %w", err)
	}
	if !slices.ContainsFunc(members, func(m models.Member) bool { return m.ID == member }) {
		return ErrMemberNotInHome
	}
	if _, err := s.sessions.UpsertSession(ctx, home, member, string(conn)); err != nil {
		return err
	}
	return s.broadcastWhosHome(ctx, home)
}

// Heartbeat touches the connection's last-heartbeat so the session stays
// present. A heartbeat for an unknown/reaped connection returns the store's
// not-found error; the hub treats that as a signal to re-join or drop.
func (s *presenceService) Heartbeat(ctx context.Context, conn ConnID) error {
	_, err := s.sessions.TouchSession(ctx, string(conn))
	return err
}

// Leave marks a member absent on disconnect: it deletes the session, invokes
// the hangup seam if wired (so an on-the-line member's drop is treated as a
// hangup), and rebroadcasts "who's home". A missing session is a no-op (the
// reaper may have already removed it).
func (s *presenceService) Leave(ctx context.Context, conn ConnID) error {
	sess, err := s.sessions.DeleteSession(ctx, string(conn))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if s.onHangup != nil {
		s.onHangup(ctx, sess.Home, sess.Member)
	}
	return s.broadcastWhosHome(ctx, sess.Home)
}

// WhosHome returns the members of a home that currently have a live session
// with a recent heartbeat — the present set, scoped to this home only.
func (s *presenceService) WhosHome(ctx context.Context, home models.HomeNumber) ([]models.Member, error) {
	return s.sessions.ListPresentMembers(ctx, home, s.cutoff())
}

// Reap drops every session whose heartbeat has aged past the timeout, invokes
// the hangup hook for each reaped session (a timed-out session is a
// disconnect, PR-E6), and rebroadcasts "who's home" for each affected home
// exactly once. It returns the set of homes whose present set may have changed
// (useful to tests). It is exported on the concrete type (not the interface)
// and driven by Run; tests call it directly with a controllable clock.
func (s *presenceService) Reap(ctx context.Context) ([]models.HomeNumber, error) {
	stale, err := s.sessions.ReapStaleSessions(ctx, s.cutoff())
	if err != nil {
		return nil, err
	}
	// Every reaped session is a disconnect: hand each (home, member) to the
	// hangup hook, mirroring Leave. The hook runs before the rebroadcast so a
	// hangup's own CALL_STATE / ON_THE_LINE pushes land first.
	if s.onHangup != nil {
		for _, sess := range stale {
			s.onHangup(ctx, sess.Home, sess.Member)
		}
	}
	// Collapse to the distinct set of affected homes so each is rebroadcast
	// once even when several of its sessions timed out together.
	seen := make(map[models.HomeNumber]struct{}, len(stale))
	affected := make([]models.HomeNumber, 0, len(stale))
	for _, sess := range stale {
		if _, ok := seen[sess.Home]; ok {
			continue
		}
		seen[sess.Home] = struct{}{}
		affected = append(affected, sess.Home)
	}
	for _, home := range affected {
		if err := s.broadcastWhosHome(ctx, home); err != nil {
			return affected, err
		}
	}
	return affected, nil
}

// Run starts the periodic reaper and blocks until ctx is cancelled. The
// composition root launches it in a goroutine. Each tick sweeps for timed-out
// sessions and rebroadcasts the homes that changed.
func (s *presenceService) Run(ctx context.Context) {
	ticker := time.NewTicker(s.reaperInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A reaper failure must not kill the loop; the next tick retries.
			_, _ = s.Reap(ctx)
		}
	}
}

// broadcastWhosHome recomputes a home's present set and pushes it to every live
// connection for that home. It is a no-op when no broadcaster is wired (e.g. in
// isolated unit tests), so presence logic stays testable without the hub.
func (s *presenceService) broadcastWhosHome(ctx context.Context, home models.HomeNumber) error {
	if s.broadcast == nil {
		return nil
	}
	members, err := s.sessions.ListPresentMembers(ctx, home, s.cutoff())
	if err != nil {
		return err
	}
	s.broadcast.BroadcastWhosHome(home, members)
	return nil
}

// Compile-time assertions.
var (
	_ PresenceService     = (*presenceService)(nil)
	_ PresenceRunner      = (*presenceService)(nil)
	_ PresenceBroadcaster = (*noopBroadcaster)(nil)
)

// PresenceRunner is implemented by a presence service that can run a background
// reaper and accept a late-bound broadcaster and hangup hook. The composition
// root depends on it to start the reaper, wire the hub back into the service,
// and wire the call service's disconnect handling in.
type PresenceRunner interface {
	PresenceService
	Run(ctx context.Context)
	SetBroadcaster(b PresenceBroadcaster)
	SetHangupHook(h HangupHook)
}

// noopBroadcaster is a no-op PresenceBroadcaster used only for the compile-time
// assertion and as a safe default in tests.
type noopBroadcaster struct{}

func (noopBroadcaster) BroadcastWhosHome(models.HomeNumber, []models.Member) {}
