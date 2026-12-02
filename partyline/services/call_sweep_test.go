package services

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
)

// Tests for PR-E7 / D-PR-E7: the call liveness sweep ends calls whose
// participants no longer have a live presence session, judged per line state,
// and recovers lines left non-Idle by a backend restart.

// sweepRig wires a concrete callService with mutable presence, manual ring
// timers, a fake machine router, and an injected clock.
type sweepRig struct {
	svc      *callService
	lines    *fakeLineStore
	homes    *fakeHomeStore
	rooms    *fakeRoomController
	bcast    *recordingCallBroadcaster
	presence *fakePresence
	machine  *fakeMachineRouter

	tmu    sync.Mutex
	timers []*manualRingTimer
	cmu    sync.Mutex
	clock  time.Time
}

var sweepEpoch = time.Date(2025, 10, 31, 12, 0, 0, 0, time.UTC)

func newSweepRig(t *testing.T, present map[models.HomeNumber][]models.Member) *sweepRig {
	t.Helper()
	rig := &sweepRig{
		lines:    newFakeLineStore(),
		homes:    newFakeHomeStore(),
		rooms:    &fakeRoomController{},
		bcast:    &recordingCallBroadcaster{},
		presence: &fakePresence{byHome: map[models.HomeNumber][]models.Member{}},
		machine:  &fakeMachineRouter{},
		clock:    sweepEpoch,
	}
	for h, ms := range present {
		rig.presence.setHome(h, ms)
	}
	rig.svc = newCallService(rig.lines, rig.homes, rig.rooms,
		WithPresenceLookup(rig.presence),
		WithCallBroadcaster(rig.bcast),
		WithMachineRouter(rig.machine),
		withSweepClock(rig.now),
		withRingTimer(func(_ time.Duration, fn func()) ringTimer {
			tm := &manualRingTimer{fn: fn}
			rig.tmu.Lock()
			rig.timers = append(rig.timers, tm)
			rig.tmu.Unlock()
			return tm
		}),
	)
	return rig
}

func (r *sweepRig) now() time.Time {
	r.cmu.Lock()
	defer r.cmu.Unlock()
	return r.clock
}

func (r *sweepRig) advance(d time.Duration) {
	r.cmu.Lock()
	defer r.cmu.Unlock()
	r.clock = r.clock.Add(d)
}

func (r *sweepRig) seedHomes(homes ...models.HomeNumber) {
	r.homes.mu.Lock()
	defer r.homes.mu.Unlock()
	for _, h := range homes {
		r.homes.homes[h] = models.Home{Number: h}
	}
}

// onlyTimer returns the single ring timer armed so far.
func (r *sweepRig) onlyTimer(t *testing.T) *manualRingTimer {
	t.Helper()
	r.tmu.Lock()
	defer r.tmu.Unlock()
	if len(r.timers) != 1 {
		t.Fatalf("ring timers armed = %d, want 1", len(r.timers))
	}
	return r.timers[0]
}

func (r *sweepRig) sweep(t *testing.T) {
	t.Helper()
	if err := r.svc.SweepDeadCalls(context.Background()); err != nil {
		t.Fatalf("SweepDeadCalls: %v", err)
	}
}

func (r *sweepRig) wantState(t *testing.T, home models.HomeNumber, want models.LineState) {
	t.Helper()
	if got := r.lines.stateOf(home); got != want {
		t.Fatalf("line %d = %s, want %s", home, got, want)
	}
}

// wantEnded asserts a home was returned to Idle with CALL_STATE=Idle and an
// empty ON_THE_LINE pushed to it.
func (r *sweepRig) wantEnded(t *testing.T, home models.HomeNumber) {
	t.Helper()
	r.wantState(t, home, models.StateIdle)
	if s, ok := r.bcast.lastCallState(home); !ok || s != models.StateIdle {
		t.Fatalf("last CALL_STATE(%d) = %v (ok=%v), want Idle", home, s, ok)
	}
	if roster, ok := r.bcast.lastOnTheLine(home); !ok || len(roster) != 0 {
		t.Fatalf("last ON_THE_LINE(%d) = %v (ok=%v), want empty", home, roster, ok)
	}
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if n := len(r.svc.onTheLine[home]); n != 0 {
		t.Fatalf("onTheLine[%d] has %d members after teardown, want 0", home, n)
	}
	if _, ok := r.svc.dialingMembers[home]; ok {
		t.Fatalf("dialingMembers[%d] still set after teardown", home)
	}
}

func homePtr(h models.HomeNumber) *models.HomeNumber { return &h }

func TestSweepActiveCall(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	callerM := models.Member{ID: "m-caller", Home: caller, Name: "Ann"}
	calleeM := models.Member{ID: "m-callee", Home: callee, Name: "Al"}

	tests := []struct {
		name    string
		dead    []models.HomeNumber
		wantEnd bool
	}{
		{name: "both sides live", dead: nil, wantEnd: false},
		{name: "caller side dead", dead: []models.HomeNumber{caller}, wantEnd: true},
		{name: "callee side dead", dead: []models.HomeNumber{callee}, wantEnd: true},
		{name: "both sides dead", dead: []models.HomeNumber{caller, callee}, wantEnd: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newSweepRig(t, map[models.HomeNumber][]models.Member{
				caller: {callerM}, callee: {calleeM},
			})
			rig.seedHomes(caller, callee)
			ctx := context.Background()
			if _, err := rig.svc.Dial(ctx, caller, callerM.ID, callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			if _, err := rig.svc.Pickup(ctx, callee, calleeM.ID); err != nil {
				t.Fatalf("Pickup: %v", err)
			}
			for _, h := range tc.dead {
				rig.presence.setHome(h, nil)
			}

			rig.sweep(t)

			if !tc.wantEnd {
				rig.wantState(t, caller, models.StateActive)
				rig.wantState(t, callee, models.StateActive)
				if got := len(rig.rooms.closed); got != 0 {
					t.Fatalf("CloseRoom calls = %d, want 0", got)
				}
				return
			}
			rig.wantEnded(t, caller)
			rig.wantEnded(t, callee)
			// The call's room (the callee's) is closed exactly once, and
			// no other room is touched: the peer is handled only once.
			if got := rig.rooms.closedFor(callee); got != 1 {
				t.Fatalf("CloseRoom(callee) = %d, want 1", got)
			}
			if got := len(rig.rooms.closed); got != 1 {
				t.Fatalf("CloseRoom calls = %d (%v), want 1", got, rig.rooms.closed)
			}
			// A second sweep finds nothing left to do.
			rig.sweep(t)
			if got := len(rig.rooms.closed); got != 1 {
				t.Fatalf("CloseRoom calls after second sweep = %d, want 1", got)
			}
		})
	}
}

// TestSweepRingingCall covers a Dialing caller and its Ringing callee. The
// callee is judged by the caller end. Home numbers are ordered both ways so
// the Ringing line is listed (and judged) first in one case and the Dialing
// line first in the other.
func TestSweepRingingCall(t *testing.T) {
	tests := []struct {
		name       string
		caller     models.HomeNumber
		callee     models.HomeNumber
		callerLive bool
	}{
		{name: "dialing listed first, caller live", caller: 10001, callee: 10002, callerLive: true},
		{name: "dialing listed first, caller dead", caller: 10001, callee: 10002, callerLive: false},
		{name: "ringing listed first, caller live", caller: 10002, callee: 10001, callerLive: true},
		{name: "ringing listed first, caller dead", caller: 10002, callee: 10001, callerLive: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			callerM := models.Member{ID: "m-caller", Home: tc.caller, Name: "Ann"}
			rig := newSweepRig(t, map[models.HomeNumber][]models.Member{
				tc.caller: {callerM},
				// The callee's present member never counts for the ring:
				// only the caller end decides.
				tc.callee: {{ID: "m-callee", Home: tc.callee, Name: "Al"}},
			})
			rig.seedHomes(tc.caller, tc.callee)
			if _, err := rig.svc.Dial(context.Background(), tc.caller, callerM.ID, tc.callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			timer := rig.onlyTimer(t)
			if !tc.callerLive {
				rig.presence.setHome(tc.caller, nil)
			}

			rig.sweep(t)

			if tc.callerLive {
				rig.wantState(t, tc.caller, models.StateDialing)
				rig.wantState(t, tc.callee, models.StateRinging)
				if got := rig.bcast.stopRingsFor(tc.callee); got != 0 {
					t.Fatalf("StopRing(callee) = %d, want 0 for a live ring", got)
				}
				timer.mu.Lock()
				stopped := timer.stopped
				timer.mu.Unlock()
				if stopped {
					t.Fatalf("ring timer stopped for a live ring")
				}
				return
			}
			rig.wantEnded(t, tc.caller)
			rig.wantState(t, tc.callee, models.StateIdle)
			if got := rig.bcast.stopRingsFor(tc.callee); got == 0 {
				t.Fatalf("StopRing(callee) not sent")
			}
			if timer.fire() {
				t.Fatalf("ring timer still fired after the sweep ended the call")
			}
			if got := rig.machine.startedCount(); got != 0 {
				t.Fatalf("StartVoicemail = %d, want 0", got)
			}
		})
	}
}

// TestSweepMachineVoicemail: after ring-out the callee is Idle and the caller
// stays Dialing while its browser records a message (no egress involved). A
// live caller is left alone; a dead caller is ended like a hangup, with the
// machine bookkeeping cleared.
func TestSweepMachineVoicemail(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	callerM := models.Member{ID: "m-caller", Home: caller, Name: "Ann"}

	for _, live := range []bool{true, false} {
		name := "caller dead"
		if live {
			name = "caller live"
		}
		t.Run(name, func(t *testing.T) {
			rig := newSweepRig(t, map[models.HomeNumber][]models.Member{caller: {callerM}})
			rig.seedHomes(caller, callee)
			if _, err := rig.svc.Dial(context.Background(), caller, callerM.ID, callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			if !rig.onlyTimer(t).fire() {
				t.Fatalf("ring timer did not fire")
			}
			rig.wantState(t, callee, models.StateIdle)
			if !live {
				rig.presence.setHome(caller, nil)
			}

			rig.sweep(t)

			machineActive := func() bool {
				rig.svc.mu.Lock()
				defer rig.svc.mu.Unlock()
				_, ok := rig.svc.machineActive[caller]
				return ok
			}
			if live {
				rig.wantState(t, caller, models.StateDialing)
				if !machineActive() {
					t.Fatalf("live caller at the machine lost its machine-active entry")
				}
				return
			}
			rig.wantEnded(t, caller)
			rig.wantState(t, callee, models.StateIdle)
			if machineActive() {
				t.Fatalf("dead caller still machine-active after the sweep")
			}
		})
	}
}

func TestSweepBusyLine(t *testing.T) {
	const busyHome = models.HomeNumber(10003)
	const target = models.HomeNumber(10002)
	member := models.Member{ID: "m-busy", Home: busyHome, Name: "Cy"}

	tests := []struct {
		name string
		live bool
		want models.LineState
	}{
		{name: "live member keeps busy", live: true, want: models.StateBusy},
		{name: "no live member returns to idle", live: false, want: models.StateIdle},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			present := map[models.HomeNumber][]models.Member{}
			if tc.live {
				present[busyHome] = []models.Member{member}
			}
			rig := newSweepRig(t, present)
			// The target's own call is untouched by the busy line's reset.
			_ = rig.lines.SaveLine(context.Background(), models.Line{Home: busyHome, State: models.StateBusy, PeerHome: homePtr(target)})

			rig.sweep(t)

			rig.wantState(t, busyHome, tc.want)
			if !tc.live {
				if s, ok := rig.bcast.lastCallState(busyHome); !ok || s != models.StateIdle {
					t.Fatalf("last CALL_STATE = %v (ok=%v), want Idle", s, ok)
				}
			}
			rig.wantState(t, target, models.StateIdle)
		})
	}
}

// TestSweepRestartRecovery seeds durable non-Idle rows into a fresh service
// (empty in-memory bookkeeping, as after a backend restart) with no live
// members, and checks every line is reset.
func TestSweepRestartRecovery(t *testing.T) {
	const a = models.HomeNumber(10001)
	const b = models.HomeNumber(10002)

	tests := []struct {
		name      string
		rows      []models.Line
		wantClose map[models.HomeNumber]int
		wantStop  []models.HomeNumber
	}{
		{
			name: "active pair",
			rows: []models.Line{
				{Home: a, State: models.StateActive, PeerHome: homePtr(b), RoomName: "home-10002"},
				{Home: b, State: models.StateActive, PeerHome: homePtr(a), RoomName: "home-10002"},
			},
			// The room owner was lost, so both ends' rooms are closed once.
			wantClose: map[models.HomeNumber]int{a: 1, b: 1},
		},
		{
			name: "dialing and ringing pair",
			rows: []models.Line{
				{Home: a, State: models.StateDialing, PeerHome: homePtr(b), RoomName: "home-10002"},
				{Home: b, State: models.StateRinging, PeerHome: homePtr(a), RoomName: "home-10002"},
			},
			wantClose: map[models.HomeNumber]int{b: 1},
			wantStop:  []models.HomeNumber{b},
		},
		{
			name: "stranded ringing with idle caller",
			rows: []models.Line{
				{Home: b, State: models.StateRinging, PeerHome: homePtr(a), RoomName: "home-10002"},
			},
			wantClose: map[models.HomeNumber]int{b: 1},
			wantStop:  []models.HomeNumber{b},
		},
		{
			name: "active end whose peer moved on",
			rows: []models.Line{
				{Home: a, State: models.StateActive, PeerHome: homePtr(b), RoomName: "home-10002"},
			},
			// Only this home's room is closed; the peer's room is not ours.
			wantClose: map[models.HomeNumber]int{a: 1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newSweepRig(t, nil)
			for _, row := range tc.rows {
				if err := rig.lines.SaveLine(context.Background(), row); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}

			rig.sweep(t)

			for _, row := range tc.rows {
				rig.wantState(t, row.Home, models.StateIdle)
				if s, ok := rig.bcast.lastCallState(row.Home); !ok || s != models.StateIdle {
					t.Fatalf("last CALL_STATE(%d) = %v (ok=%v), want Idle", row.Home, s, ok)
				}
			}
			total := 0
			for h, n := range tc.wantClose {
				if got := rig.rooms.closedFor(h); got != n {
					t.Fatalf("CloseRoom(%d) = %d, want %d", h, got, n)
				}
				total += n
			}
			if got := len(rig.rooms.closed); got != total {
				t.Fatalf("CloseRoom calls = %v, want %d total", rig.rooms.closed, total)
			}
			for _, h := range tc.wantStop {
				if rig.bcast.stopRingsFor(h) == 0 {
					t.Fatalf("StopRing(%d) not sent", h)
				}
			}
		})
	}
}

// TestSweepSkipsRecentlyWrittenLine: a line written within the grace window is
// left alone (a transition may still be recording its participant); once the
// injected clock passes the grace it is swept.
func TestSweepSkipsRecentlyWrittenLine(t *testing.T) {
	const a = models.HomeNumber(10001)
	rig := newSweepRig(t, nil)
	_ = rig.lines.SaveLine(context.Background(), models.Line{
		Home: a, State: models.StateBusy, PeerHome: homePtr(10002), UpdatedAt: sweepEpoch.Add(-time.Second),
	})

	rig.sweep(t)
	rig.wantState(t, a, models.StateBusy)

	rig.advance(DefaultCallSweepInterval)
	rig.sweep(t)
	rig.wantState(t, a, models.StateIdle)
}

// TestSweepLineFailureDoesNotStopSweep: a presence lookup failure on one line
// is reported, never treated as dead, and the other lines are still swept.
func TestSweepLineFailureDoesNotStopSweep(t *testing.T) {
	const failing = models.HomeNumber(10001)
	const other = models.HomeNumber(10002)
	rig := newSweepRig(t, nil)
	rig.presence.failFor = map[models.HomeNumber]error{failing: errors.New("presence down")}
	ctx := context.Background()
	_ = rig.lines.SaveLine(ctx, models.Line{Home: failing, State: models.StateBusy, PeerHome: homePtr(10009)})
	_ = rig.lines.SaveLine(ctx, models.Line{Home: other, State: models.StateBusy, PeerHome: homePtr(10009)})

	if err := rig.svc.SweepDeadCalls(ctx); err == nil {
		t.Fatalf("SweepDeadCalls error = nil, want the lookup failure reported")
	}
	rig.wantState(t, failing, models.StateBusy)
	rig.wantState(t, other, models.StateIdle)
}

// TestRunSweeperSweepsOnTick drives RunSweeper with an injected ticker: a tick
// runs a sweep, and cancelling the context stops the loop.
func TestRunSweeperSweepsOnTick(t *testing.T) {
	const a = models.HomeNumber(10001)
	ticks := make(chan time.Time)
	stopped := make(chan struct{})
	rig := newSweepRig(t, nil)
	withSweepTicker(func(time.Duration) (<-chan time.Time, func()) {
		return ticks, func() { close(stopped) }
	})(rig.svc)
	_ = rig.lines.SaveLine(context.Background(), models.Line{Home: a, State: models.StateBusy, PeerHome: homePtr(10002)})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		rig.svc.RunSweeper(ctx, time.Second, func(err error) { t.Errorf("sweep error: %v", err) })
		close(done)
	}()

	ticks <- sweepEpoch
	// A second send only completes once the first sweep has returned.
	ticks <- sweepEpoch
	rig.wantState(t, a, models.StateIdle)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("RunSweeper did not return after cancel")
	}
	select {
	case <-stopped:
	default:
		t.Fatalf("ticker was not stopped")
	}
}
