package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/odannyc/partyline/partyline/models"
)

// DefaultCallSweepInterval is how often the call liveness sweep (PR-E7 /
// D-PR-E7) runs. It matches the presence reaper interval (defaultReaperInterval)
// so a call is checked about as often as sessions are reaped. A participant only
// counts as dead once their presence session has timed out (WhosHome excludes
// them), so the worst-case time from a client dying to its call ending is the
// presence timeout plus one sweep interval (~30s + 10s).
const DefaultCallSweepInterval = defaultReaperInterval

// CallSweeper is the optional capability of the default CallService that the
// composition root type-asserts to start the call liveness sweep, mirroring
// PresenceRunner. It is kept off the CallService interface so the server's
// test doubles do not need to implement it.
type CallSweeper interface {
	// SweepDeadCalls checks every non-Idle line once and ends the calls whose
	// participants no longer have a live presence session (PR-E7).
	SweepDeadCalls(ctx context.Context) error
	// RunSweeper runs SweepDeadCalls every interval until ctx is cancelled.
	// Each sweep error is passed to report (nil ignores it); a failed sweep
	// never stops the loop.
	RunSweeper(ctx context.Context, interval time.Duration, report func(error))
}

// realSweepTicker is the production sweep ticker.
func realSweepTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// withSweepClock injects the clock the sweep compares line UpdatedAt against
// (unexported: tests only).
func withSweepClock(now func() time.Time) CallOption {
	return func(s *callService) {
		if now != nil {
			s.now = now
		}
	}
}

// withSweepTicker injects the sweep loop's ticker so a test can drive ticks by
// hand (unexported: tests only).
func withSweepTicker(factory func(d time.Duration) (<-chan time.Time, func())) CallOption {
	return func(s *callService) {
		if factory != nil {
			s.newSweepTicker = factory
		}
	}
}

// RunSweeper runs the liveness sweep every interval until ctx is cancelled. A
// non-positive interval falls back to DefaultCallSweepInterval.
func (s *callService) RunSweeper(ctx context.Context, interval time.Duration, report func(error)) {
	if interval <= 0 {
		interval = DefaultCallSweepInterval
	}
	ticks, stop := s.newSweepTicker(interval)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if err := s.SweepDeadCalls(ctx); err != nil && report != nil {
				report(err)
			}
		}
	}
}

// SweepDeadCalls ends calls nobody is on anymore (PR-E7 / D-PR-E7). Liveness
// comes from the presence lookup: WhosHome returns only members whose session
// has heartbeated within the presence timeout. For each non-Idle line:
//
//   - Active or Dialing: the end is live if any member of its on-the-line set
//     is in WhosHome. Otherwise (including an empty set, e.g. after a backend
//     restart lost the in-memory bookkeeping) the call is ended from that end:
//     room closed, rings stopped, both ends Idle, rosters cleared. A Dialing
//     caller at the answering machine is live while its dialing member's
//     session is (it records in the browser, no egress involved); a dead one
//     is ended like a hangup and writes no message.
//   - Ringing: the callee side has no participants by design, so it is judged
//     by the caller end. A caller that is still Dialing this home with a live
//     participant keeps the ring; a dead caller ends the call from the caller
//     end; a caller that no longer points back at this home leaves a stranded
//     ring, which is stopped and returned to Idle.
//   - Busy: returns to Idle when the home has no live member at all.
//
// A line written within sweepGrace is skipped so the sweep never races a
// transition that is still adding its participant (Dial and Pickup write the
// line before recording the member). Each line is handled independently: a
// failure is collected and the sweep moves on. A home torn down as the peer of
// an earlier line is not processed again, and every line is re-read before it
// is judged. With no presence lookup wired the sweep cannot judge liveness and
// does nothing.
func (s *callService) SweepDeadCalls(ctx context.Context) error {
	if s.presence == nil {
		return nil
	}
	lines, err := s.lines.ListNonIdleLines(ctx)
	if err != nil {
		return fmt.Errorf("partyline/services: sweep: list lines: %w", err)
	}
	handled := map[models.HomeNumber]bool{}
	var errs []error
	for _, listed := range lines {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if handled[listed.Home] {
			continue
		}
		if err := s.sweepLine(ctx, listed.Home, handled); err != nil {
			errs = append(errs, fmt.Errorf("partyline/services: sweep home %d: %w", listed.Home, err))
		}
	}
	return errors.Join(errs...)
}

// sweepLine judges one home's line and ends it if nobody live is on it. It
// records every home it tears down in handled.
func (s *callService) sweepLine(ctx context.Context, home models.HomeNumber, handled map[models.HomeNumber]bool) error {
	// Re-read: an earlier line in this sweep (or a concurrent operation) may
	// have changed this one since it was listed.
	line, err := s.getLine(ctx, home)
	if err != nil {
		return err
	}
	if line.State == models.StateIdle || s.recentlyWritten(line) {
		return nil
	}

	switch line.State {
	case models.StateBusy:
		present, err := s.presence.WhosHome(ctx, home)
		if err != nil {
			return err
		}
		if len(present) > 0 {
			return nil
		}
		handled[home] = true
		_, err = s.transition(ctx, line, models.StateIdle, nil, "")
		return err

	case models.StateActive, models.StateDialing:
		live, err := s.endIsLive(ctx, home)
		if err != nil || live {
			return err
		}
		return s.endDeadCall(ctx, line, handled)

	case models.StateRinging:
		caller, linked, err := s.linkedPeer(ctx, line)
		if err != nil {
			return err
		}
		if linked && caller.State == models.StateDialing {
			if s.recentlyWritten(caller) {
				return nil
			}
			live, err := s.endIsLive(ctx, caller.Home)
			if err != nil || live {
				return err
			}
			// The caller end is dead: end the call from there, which also
			// stops this ring and returns this callee to Idle.
			return s.endDeadCall(ctx, caller, handled)
		}
		// No caller is dialing this home anymore: the ring is stranded.
		handled[home] = true
		return s.endStrandedRing(ctx, line)
	}
	return nil
}

// recentlyWritten reports whether a line was written within sweepGrace. A zero
// UpdatedAt (a store that does not stamp it) is treated as old.
func (s *callService) recentlyWritten(line models.Line) bool {
	if line.UpdatedAt.IsZero() || s.sweepGrace <= 0 {
		return false
	}
	return s.now().Sub(line.UpdatedAt) < s.sweepGrace
}

// endIsLive reports whether any member on a home's side of the line (its
// on-the-line set) currently has a live presence session. An empty or
// untracked set is not live.
func (s *callService) endIsLive(ctx context.Context, home models.HomeNumber) (bool, error) {
	s.mu.Lock()
	tracked := make(map[models.MemberID]struct{}, len(s.onTheLine[home]))
	for id := range s.onTheLine[home] {
		tracked[id] = struct{}{}
	}
	s.mu.Unlock()
	if len(tracked) == 0 {
		return false, nil
	}
	present, err := s.presence.WhosHome(ctx, home)
	if err != nil {
		return false, err
	}
	for _, m := range present {
		if _, ok := tracked[m.ID]; ok {
			return true, nil
		}
	}
	return false, nil
}

// linkedPeer returns the other end of line's call when that end still points
// back at line's home (non-Idle with PeerHome == line.Home). A peer that has
// moved on (Idle, or on a different call) is not linked and must not be torn
// down with this line.
func (s *callService) linkedPeer(ctx context.Context, line models.Line) (models.Line, bool, error) {
	if line.PeerHome == nil || *line.PeerHome == line.Home {
		return models.Line{}, false, nil
	}
	peer, err := s.getLine(ctx, *line.PeerHome)
	if err != nil {
		return models.Line{}, false, err
	}
	if peer.State == models.StateIdle || peer.PeerHome == nil || *peer.PeerHome != line.Home {
		return peer, false, nil
	}
	return peer, true, nil
}

// endDeadCall ends a call from an Active or Dialing end with no live
// participant, reusing the hangup teardown paths. Room and ring cleanup is
// best-effort: a LiveKit error must not keep a dead call's lines wedged.
func (s *callService) endDeadCall(ctx context.Context, line models.Line, handled map[models.HomeNumber]bool) error {
	home := line.Home
	handled[home] = true
	peer, linked, err := s.linkedPeer(ctx, line)
	if err != nil {
		return err
	}
	if linked {
		handled[peer.Home] = true
	}

	if line.State == models.StateDialing {
		// A dead caller that was leaving an answering-machine message: end it
		// exactly as its hangup would (caller back to Idle, bookkeeping
		// cleared). No message is written here; an unused voicemail token
		// simply expires.
		if _, done, err := s.leaveMachineOnHangup(ctx, line); done || err != nil {
			return err
		}
		if linked {
			// Abandoned ring: same teardown as the caller hanging up during
			// ring (room released, bell silenced, both ends Idle, dialer off
			// the roster). Also cancel the pending ring-out so it never routes
			// a dead call to the machine.
			s.cancelRingTimer(peer.Home)
			_, err := s.hangupDuringRing(ctx, line)
			return err
		}
		// The callee has moved on: reset only this caller's line.
		s.forgetDialingMember(home)
		s.removeDialingCaller(ctx, home)
		_, err := s.transition(ctx, line, models.StateIdle, nil, "")
		return err
	}

	// Active: close the room, then the shared last-participant-out teardown.
	s.closeDeadCallRoom(ctx, line, peer.Home, linked)
	own := line
	if !linked {
		// Never touch a peer that is no longer on this call.
		own.PeerHome = nil
	}
	// endConnectedCall also clears and rebroadcasts both rosters.
	if err := s.endConnectedCall(ctx, own); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.dialingMembers, home)
	if linked {
		delete(s.dialingMembers, peer.Home)
	}
	s.mu.Unlock()
	return nil
}

// closeDeadCallRoom closes the room of a dead Active call, best-effort. The
// room belongs to the callee. When the in-memory owner is known it closes that
// room (if it is one of this call's ends). When it was lost (a backend restart)
// it closes this home's room and, if the peer is still on the call, the peer's
// room too: rooms are per home, so both belong to this call, and closing a
// room that does not exist is harmless.
func (s *callService) closeDeadCallRoom(ctx context.Context, line models.Line, peer models.HomeNumber, linked bool) {
	s.mu.Lock()
	owner, known := s.roomOwner[line.RoomName]
	s.mu.Unlock()
	if known {
		if owner == line.Home || (linked && owner == peer) {
			_ = s.livekit.CloseRoom(ctx, owner)
		}
		return
	}
	_ = s.livekit.CloseRoom(ctx, line.Home)
	if linked {
		_ = s.livekit.CloseRoom(ctx, peer)
	}
}

// endStrandedRing returns a Ringing callee whose caller is gone to Idle: the
// pending ring-out is cancelled, the bell silenced, and the callee's unused
// room released (best-effort).
func (s *callService) endStrandedRing(ctx context.Context, line models.Line) error {
	s.cancelRingTimer(line.Home)
	s.bcast.StopRing(line.Home)
	_ = s.livekit.CloseRoom(ctx, line.Home)
	s.forgetRoomOwner(line.RoomName)
	_, err := s.transition(ctx, line, models.StateIdle, nil, "")
	return err
}

// Compile-time assertion: the default CallService offers the sweep.
var _ CallSweeper = (*callService)(nil)
