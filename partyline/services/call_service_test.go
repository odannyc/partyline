package services

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// --- Test doubles for the CallService's ports --------------------------------
//
// These fakes stand in for the real store + infrastructure the call service
// depends on so the signaling state machine can be driven in isolation, without
// Postgres, LiveKit, or the WebSocket hub. Each mirrors the contract its real
// counterpart promises: the line store persists one row per home (ErrNotFound
// for an unseen home), the room controller records ensure/close calls, the
// presence lookup returns a fixed present set, and the broadcaster records
// every fan-out so the tests can assert RING / CALL_STATE / ON_THE_LINE.

// fakeLineStore is an in-memory store.LineStore: one Line per home, keyed by
// home number. A home that has never been written reports ErrNotFound, which
// the service treats as a free (Idle) line.
type fakeLineStore struct {
	mu    sync.Mutex
	lines map[models.HomeNumber]models.Line
}

func newFakeLineStore() *fakeLineStore {
	return &fakeLineStore{lines: map[models.HomeNumber]models.Line{}}
}

func (f *fakeLineStore) GetLine(_ context.Context, home models.HomeNumber) (models.Line, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line, ok := f.lines[home]
	if !ok {
		return models.Line{}, store.ErrNotFound
	}
	return line, nil
}

func (f *fakeLineStore) SaveLine(_ context.Context, line models.Line) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines[line.Home] = line
	return nil
}

// ListNonIdleLines returns every stored line whose state is not Idle, ordered
// by home number (the postgres query's order).
func (f *fakeLineStore) ListNonIdleLines(_ context.Context) ([]models.Line, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []models.Line{}
	for _, line := range f.lines {
		if line.State != "" && line.State != models.StateIdle {
			out = append(out, line)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Home < out[j].Home })
	return out, nil
}

// stateOf returns the stored state for a home, defaulting to Idle when the line
// was never written (mirrors the service's free-line convention).
func (f *fakeLineStore) stateOf(home models.HomeNumber) models.LineState {
	f.mu.Lock()
	defer f.mu.Unlock()
	line, ok := f.lines[home]
	if !ok || line.State == "" {
		return models.StateIdle
	}
	return line.State
}

// fakeRoomController records EnsureRoom / CloseRoom so tests can assert the
// stubbed LiveKit room lifecycle was driven. EnsureRoom returns a deterministic
// room name ("home-<number>") matching the design's room mapping.
type fakeRoomController struct {
	mu        sync.Mutex
	ensured   []models.HomeNumber
	closed    []models.HomeNumber
	minted    []mintedToken
	ensureErr error
	mintErr   error
}

// mintedToken records one MintToken call so a test can assert scoped
// per-participant tokens were issued for the right room (home) and identity.
type mintedToken struct {
	home     models.HomeNumber
	identity string
}

func (f *fakeRoomController) EnsureRoom(_ context.Context, home models.HomeNumber) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ensureErr != nil {
		return "", f.ensureErr
	}
	f.ensured = append(f.ensured, home)
	return "home-" + itoa(int(home)), nil
}

// MintToken records a per-participant token mint and returns a deterministic,
// scoped token string ("tok:home-<home>:<identity>") so a test can assert the
// token is confined to exactly the room+identity it was minted for. A seeded
// mintErr lets a test drive the room/token-failure path (graceful revert).
func (f *fakeRoomController) MintToken(_ context.Context, home models.HomeNumber, identity string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mintErr != nil {
		return "", f.mintErr
	}
	f.minted = append(f.minted, mintedToken{home: home, identity: identity})
	return "tok:home-" + itoa(int(home)) + ":" + identity, nil
}

func (f *fakeRoomController) mintedFor(home models.HomeNumber) []mintedToken {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []mintedToken
	for _, m := range f.minted {
		if m.home == home {
			out = append(out, m)
		}
	}
	return out
}

func (f *fakeRoomController) CloseRoom(_ context.Context, home models.HomeNumber) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, home)
	return nil
}

func (f *fakeRoomController) ensuredFor(home models.HomeNumber) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, h := range f.ensured {
		if h == home {
			n++
		}
	}
	return n
}

func (f *fakeRoomController) closedFor(home models.HomeNumber) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, h := range f.closed {
		if h == home {
			n++
		}
	}
	return n
}

// fakePresence is a store.PresenceLookup: each home maps to its set of present
// (live-session) members. The call service rings exactly these members on a
// dial, so a test can assert the ring fanned out to every one of them. setHome
// replaces a home's live set so a liveness test can let a member time out.
type fakePresence struct {
	mu     sync.Mutex
	byHome map[models.HomeNumber][]models.Member
	// failFor makes WhosHome fail for a home (lookup-error tests).
	failFor map[models.HomeNumber]error
}

func (f *fakePresence) WhosHome(_ context.Context, home models.HomeNumber) ([]models.Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failFor[home]; err != nil {
		return nil, err
	}
	return append([]models.Member(nil), f.byHome[home]...), nil
}

// setHome replaces a home's live members (nil or empty: nobody is live there).
func (f *fakePresence) setHome(home models.HomeNumber, members []models.Member) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byHome == nil {
		f.byHome = map[models.HomeNumber][]models.Member{}
	}
	f.byHome[home] = members
}

// ringEvent / callStateEvent / onTheLineEvent capture one broadcast each so a
// test can reconstruct exactly what was pushed and to which home.
type ringEvent struct {
	home     models.HomeNumber
	fromHome models.HomeNumber
	fromName string
}

type callStateEvent struct {
	home  models.HomeNumber
	state models.LineState
}

type onTheLineEvent struct {
	home    models.HomeNumber
	members []models.Member
}

// admitEvent captures one JOIN_ROOM admission so a test can assert which
// participant was admitted to which room with which scoped token.
type admitEvent struct {
	home     models.HomeNumber
	identity string
	room     string
	token    string
}

// recordingCallBroadcaster captures every RING / STOP_RING / CALL_STATE /
// ON_THE_LINE / JOIN_ROOM fan-out so tests can assert the signaling the service
// emitted.
type recordingCallBroadcaster struct {
	mu         sync.Mutex
	rings      []ringEvent
	stopRings  []models.HomeNumber
	callStates []callStateEvent
	onTheLines []onTheLineEvent
	admits     []admitEvent
	answered   []machineAnsweredEvent
}

// machineAnsweredEvent captures one MACHINE_ANSWERED delivery.
type machineAnsweredEvent struct {
	callerHome   models.HomeNumber
	callerMember models.MemberID
	offer        VoicemailOffer
}

func (r *recordingCallBroadcaster) MachineAnswered(callerHome models.HomeNumber, callerMember models.MemberID, offer VoicemailOffer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answered = append(r.answered, machineAnsweredEvent{callerHome: callerHome, callerMember: callerMember, offer: offer})
}

// machineAnswers returns every MACHINE_ANSWERED delivered so far.
func (r *recordingCallBroadcaster) machineAnswers() []machineAnsweredEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]machineAnsweredEvent(nil), r.answered...)
}

func (r *recordingCallBroadcaster) BroadcastRing(home models.HomeNumber, fromHome models.HomeNumber, fromName string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rings = append(r.rings, ringEvent{home: home, fromHome: fromHome, fromName: fromName})
}

func (r *recordingCallBroadcaster) StopRing(home models.HomeNumber) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopRings = append(r.stopRings, home)
}

func (r *recordingCallBroadcaster) BroadcastCallState(home models.HomeNumber, state models.LineState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.callStates = append(r.callStates, callStateEvent{home: home, state: state})
}

func (r *recordingCallBroadcaster) BroadcastOnTheLine(home models.HomeNumber, members []models.Member) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := append([]models.Member(nil), members...)
	r.onTheLines = append(r.onTheLines, onTheLineEvent{home: home, members: cp})
}

func (r *recordingCallBroadcaster) Admit(home models.HomeNumber, identity string, room string, token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.admits = append(r.admits, admitEvent{home: home, identity: identity, room: room, token: token})
}

// admitsFor returns every JOIN_ROOM admission delivered to a given home.
func (r *recordingCallBroadcaster) admitsFor(home models.HomeNumber) []admitEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []admitEvent
	for _, e := range r.admits {
		if e.home == home {
			out = append(out, e)
		}
	}
	return out
}

// lastOnTheLine returns the most recent roster pushed to a home (the live state
// its panel would show) and whether any was pushed at all.
func (r *recordingCallBroadcaster) lastOnTheLine(home models.HomeNumber) ([]models.Member, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.onTheLines) - 1; i >= 0; i-- {
		if r.onTheLines[i].home == home {
			return r.onTheLines[i].members, true
		}
	}
	return nil, false
}

func (r *recordingCallBroadcaster) ringsFor(home models.HomeNumber) []ringEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []ringEvent
	for _, e := range r.rings {
		if e.home == home {
			out = append(out, e)
		}
	}
	return out
}

func (r *recordingCallBroadcaster) stopRingsFor(home models.HomeNumber) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, h := range r.stopRings {
		if h == home {
			n++
		}
	}
	return n
}

func (r *recordingCallBroadcaster) lastCallState(home models.HomeNumber) (models.LineState, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.callStates) - 1; i >= 0; i-- {
		if r.callStates[i].home == home {
			return r.callStates[i].state, true
		}
	}
	return "", false
}

// callTestRig bundles a wired CallService with its fakes so each test can build
// one in a line and reach into the doubles for assertions.
type callTestRig struct {
	svc   CallService
	lines *fakeLineStore
	homes *fakeHomeStore
	rooms *fakeRoomController
	bcast *recordingCallBroadcaster
}

// newCallTestRig constructs a CallService over fresh fakes. present maps each
// home to the members the presence lookup reports for it (who gets rung).
func newCallTestRig(t *testing.T, present map[models.HomeNumber][]models.Member) *callTestRig {
	t.Helper()
	lines := newFakeLineStore()
	homes := newFakeHomeStore()
	rooms := &fakeRoomController{}
	bcast := &recordingCallBroadcaster{}
	presence := &fakePresence{byHome: present}
	svc := NewCallService(lines, homes, rooms,
		WithPresenceLookup(presence),
		WithCallBroadcaster(bcast),
	)
	return &callTestRig{svc: svc, lines: lines, homes: homes, rooms: rooms, bcast: bcast}
}

// seedHomeNumber registers a home in the home store so Dial's existence check
// passes. The key hash is irrelevant to call signaling.
func (r *callTestRig) seedHomeNumber(t *testing.T, home models.HomeNumber) {
	t.Helper()
	r.homes.mu.Lock()
	r.homes.homes[home] = models.Home{Number: home}
	r.homes.mu.Unlock()
}

func ringHomes(events []ringEvent) []models.HomeNumber {
	out := make([]models.HomeNumber, 0, len(events))
	for _, e := range events {
		out = append(out, e.home)
	}
	return out
}

// TestDialRingsToRingingFanOut covers Requirements 8.1 and 8.2: a dial to a home
// with a free line transitions the caller to Dialing and the callee to Ringing,
// ensures the (stubbed) LiveKit room, and fans a single RING out to the callee
// home — carrying the caller's home — so every present member's bell rings. The
// present-member count is varied via a table so the fan-out is proven across 1,
// 2, and 3 present members.
func TestDialRingsToRingingFanOut(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const dialingMember = models.MemberID("m-caller")

	tests := []struct {
		name    string
		present []models.Member
	}{
		{
			name: "one present member",
			present: []models.Member{
				{ID: "m-1", Home: callee, Name: "Al"},
			},
		},
		{
			name: "two present members",
			present: []models.Member{
				{ID: "m-1", Home: callee, Name: "Al"},
				{ID: "m-2", Home: callee, Name: "Bo"},
			},
		},
		{
			name: "three present members",
			present: []models.Member{
				{ID: "m-1", Home: callee, Name: "Al"},
				{ID: "m-2", Home: callee, Name: "Bo"},
				{ID: "m-3", Home: callee, Name: "Cy"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				callee: tt.present,
			})
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			view, err := rig.svc.Dial(ctx, caller, dialingMember, callee)
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}

			// 8.1: the callee's line is Ringing, the caller's is Dialing.
			if view.State != models.StateRinging {
				t.Fatalf("returned view state = %s, want Ringing", view.State)
			}
			if got := rig.lines.stateOf(callee); got != models.StateRinging {
				t.Fatalf("callee line = %s, want Ringing", got)
			}
			if got := rig.lines.stateOf(caller); got != models.StateDialing {
				t.Fatalf("caller line = %s, want Dialing", got)
			}

			// The stubbed room is ensured exactly once for the callee's line.
			if got := rig.rooms.ensuredFor(callee); got != 1 {
				t.Fatalf("EnsureRoom(callee) called %d times, want 1", got)
			}

			// 8.2: RING is fanned to the callee home exactly once (the hub
			// delivers it to every present member) and carries the caller's
			// home. The number of present members is the hub's concern; the
			// service rings the home, so one RING event per dial is correct.
			rings := rig.bcast.ringsFor(callee)
			if len(rings) != 1 {
				t.Fatalf("RING events for callee = %d, want 1 (got homes %v)", len(rings), ringHomes(rig.bcast.rings))
			}
			if rings[0].fromHome != caller {
				t.Fatalf("RING fromHome = %d, want %d", rings[0].fromHome, caller)
			}
			// The caller's home is never rung by its own outbound dial.
			if got := len(rig.bcast.ringsFor(caller)); got != 0 {
				t.Fatalf("caller home was rung %d times, want 0", got)
			}

			// CALL_STATE was pushed for both ends reflecting the transition.
			if s, ok := rig.bcast.lastCallState(callee); !ok || s != models.StateRinging {
				t.Fatalf("last CALL_STATE(callee) = %v (ok=%v), want Ringing", s, ok)
			}
			if s, ok := rig.bcast.lastCallState(caller); !ok || s != models.StateDialing {
				t.Fatalf("last CALL_STATE(caller) = %v (ok=%v), want Dialing", s, ok)
			}
		})
	}
}

// TestDialRingCarriesCallerName asserts RING carries the CALLER home's display
// name for caller ID, and "" when the caller home is unnamed (PR-G7).
func TestDialRingCarriesCallerName(t *testing.T) {
	const (
		caller = models.HomeNumber(10001)
		callee = models.HomeNumber(10002)
	)
	tests := []struct {
		name       string
		callerName string
	}{
		{name: "named caller home", callerName: "The Addams"},
		{name: "unnamed caller home", callerName: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newCallTestRig(t, nil)
			rig.seedHomeNumber(t, callee)
			rig.homes.mu.Lock()
			rig.homes.homes[caller] = models.Home{Number: caller, Name: tt.callerName}
			rig.homes.mu.Unlock()

			if _, err := rig.svc.Dial(context.Background(), caller, "m-caller", callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			rings := rig.bcast.ringsFor(callee)
			if len(rings) != 1 {
				t.Fatalf("RING events for callee = %d, want 1", len(rings))
			}
			if rings[0].fromHome != caller || rings[0].fromName != tt.callerName {
				t.Fatalf("RING from = (%d, %q), want (%d, %q)", rings[0].fromHome, rings[0].fromName, caller, tt.callerName)
			}
		})
	}
}

// TestDialUnknownNumberNotInService asserts dialing a home that does not exist
// returns ErrNumberNotInService and never rings or transitions a line (the
// minimal not-in-service guard the skeleton owns).
func TestDialUnknownNumberNotInService(t *testing.T) {
	const caller = models.HomeNumber(10001)
	rig := newCallTestRig(t, nil)
	// Deliberately do NOT seed the callee home.

	_, err := rig.svc.Dial(context.Background(), caller, "m-caller", 99999)
	if !errors.Is(err, ErrNumberNotInService) {
		t.Fatalf("Dial(unknown) err = %v, want ErrNumberNotInService", err)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s, want Idle (dial rejected)", got)
	}
	if len(rig.bcast.rings) != 0 {
		t.Fatalf("unexpected RING events: %v", ringHomes(rig.bcast.rings))
	}
}

// Note: busy-line classification (a dial against a line a DIFFERENT call
// already owns) is Requirement 11 and is the explicit subject of tasks 7.1/7.4,
// not 4.4. It is deliberately NOT tested here so this task stays scoped to its
// named requirements (6.1, 6.6, 8.1, 8.2, 8.4). During 4.4 the busy edge also
// surfaced a design/implementation mismatch — the Dial pseudocode sets the
// caller Idle->Busy directly, but the formal state machine only permits
// Dialing->Busy — which belongs to the step-7 busy work to resolve, with its
// own test, rather than here.

// TestPickupRingingToActive covers Requirements 8.3 and 8.4: a present member of
// a Ringing home picks up, moving the callee's line Ringing -> Active, silencing
// the bell (STOP_RING), and pulling the caller side Dialing -> Active so both
// ends agree. The answering member appears on the line.
func TestPickupRingingToActive(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const answerer = models.MemberID("m-callee")

	answererMember := models.Member{ID: answerer, Home: callee, Name: "Al"}
	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {answererMember},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}

	view, err := rig.svc.Pickup(ctx, callee, answerer)
	if err != nil {
		t.Fatalf("Pickup: %v", err)
	}

	// 8.4: Ringing -> Active on the callee, and the caller follows to Active.
	if view.State != models.StateActive {
		t.Fatalf("pickup view state = %s, want Active", view.State)
	}
	if got := rig.lines.stateOf(callee); got != models.StateActive {
		t.Fatalf("callee line = %s, want Active", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateActive {
		t.Fatalf("caller line = %s, want Active (peer follows)", got)
	}
	// The bell was silenced on the callee browsers.
	if got := rig.bcast.stopRingsFor(callee); got != 1 {
		t.Fatalf("StopRing(callee) called %d times, want 1", got)
	}
	// The answering member is on the line.
	if !onLineHas(view.OnTheLine, answerer) {
		t.Fatalf("on-the-line = %v, want to contain %s", view.OnTheLine, answerer)
	}
}

// TestPickupWhenNotRinging asserts a pickup against an Idle line (nothing to
// answer) is rejected with ErrNotRinging and leaves the line Idle.
func TestPickupWhenNotRinging(t *testing.T) {
	const home = models.HomeNumber(10001)
	rig := newCallTestRig(t, nil)

	_, err := rig.svc.Pickup(context.Background(), home, "m-1")
	if !errors.Is(err, ErrNotRinging) {
		t.Fatalf("Pickup(idle) err = %v, want ErrNotRinging", err)
	}
	if got := rig.lines.stateOf(home); got != models.StateIdle {
		t.Fatalf("line = %s, want Idle", got)
	}
}

// TestHangupActiveToIdle covers the Active -> Idle hangup transition: the sole
// participant hangs up, the room is closed, and BOTH ends of the call return to
// Idle. It drives a full Dial -> Pickup -> Hangup so the transition runs against
// real prior state rather than a hand-seeded line.
func TestHangupActiveToIdle(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const answerer = models.MemberID("m-callee")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: answerer, Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, answerer); err != nil {
		t.Fatalf("Pickup: %v", err)
	}

	view, err := rig.svc.Hangup(ctx, callee, answerer)
	if err != nil {
		t.Fatalf("Hangup: %v", err)
	}

	// Active -> Idle on both ends.
	if view.State != models.StateIdle {
		t.Fatalf("hangup view state = %s, want Idle", view.State)
	}
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("callee line = %s, want Idle", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s, want Idle (peer returned)", got)
	}
	// The room was closed exactly once when the last participant left.
	if got := rig.rooms.closedFor(callee); got != 1 {
		t.Fatalf("CloseRoom(callee) called %d times, want 1", got)
	}
	// Nobody is left on the line.
	if len(view.OnTheLine) != 0 {
		t.Fatalf("on-the-line after hangup = %v, want empty", view.OnTheLine)
	}
}

// TestHangupWhenNotActive asserts a hangup against a line that is not Active is
// rejected with ErrNotActive.
func TestHangupWhenNotActive(t *testing.T) {
	const home = models.HomeNumber(10001)
	rig := newCallTestRig(t, nil)

	_, err := rig.svc.Hangup(context.Background(), home, "m-1")
	if !errors.Is(err, ErrNotActive) {
		t.Fatalf("Hangup(idle) err = %v, want ErrNotActive", err)
	}
}

// --- Table-driven signaling sequences ----------------------------------------
//
// The focused tests above pin one transition each. This block scripts the whole
// signaling machine end to end — Dial -> (Pickup) -> Hangup across two homes —
// and asserts, at each checkpoint, that BOTH homes' lines are only ever in a
// valid state and that the transition matches the machine (Req 8.1, 8.2, 8.4).
// It is the Go mirror of the frontend reducer table below.

type callStep struct {
	kind   string            // "dial", "pickup", "hangup"
	home   models.HomeNumber // actor's home (pickup/hangup) or caller (dial)
	member models.MemberID
	target models.HomeNumber // dial only: the callee
	// want is the expected line state per home AFTER the step.
	want map[models.HomeNumber]models.LineState
}

// TestCallSignalingSequences drives scripted call lifecycles against two homes
// and checkpoints each home's line state after every step, asserting the state
// is always one of the five valid LineStates and matches the machine.
func TestCallSignalingSequences(t *testing.T) {
	const a = models.HomeNumber(10001)
	const b = models.HomeNumber(10002)
	const aMember = models.MemberID("m-a")
	const bMember = models.MemberID("m-b")

	tests := []struct {
		name  string
		steps []callStep
	}{
		{
			// 8.1/8.2: a dial puts the caller in Dialing and the callee in
			// Ringing.
			name: "dial moves caller to Dialing and callee to Ringing",
			steps: []callStep{
				{kind: "dial", home: a, member: aMember, target: b, want: map[models.HomeNumber]models.LineState{
					a: models.StateDialing,
					b: models.StateRinging,
				}},
			},
		},
		{
			// 8.4: a pickup moves both ends to Active.
			name: "pickup moves both ends to Active",
			steps: []callStep{
				{kind: "dial", home: a, member: aMember, target: b},
				{kind: "pickup", home: b, member: bMember, want: map[models.HomeNumber]models.LineState{
					a: models.StateActive,
					b: models.StateActive,
				}},
			},
		},
		{
			// Full lifecycle: dial -> pickup -> hangup returns both to Idle.
			name: "full lifecycle returns both ends to Idle",
			steps: []callStep{
				{kind: "dial", home: a, member: aMember, target: b},
				{kind: "pickup", home: b, member: bMember},
				{kind: "hangup", home: b, member: bMember, want: map[models.HomeNumber]models.LineState{
					a: models.StateIdle,
					b: models.StateIdle,
				}},
			},
		},
		{
			// Calls can be placed in either direction once the line is free
			// again; the machine returns cleanly to Idle between calls.
			name: "second call in the reverse direction after teardown",
			steps: []callStep{
				{kind: "dial", home: a, member: aMember, target: b},
				{kind: "pickup", home: b, member: bMember},
				{kind: "hangup", home: b, member: bMember},
				{kind: "dial", home: b, member: bMember, target: a, want: map[models.HomeNumber]models.LineState{
					a: models.StateRinging,
					b: models.StateDialing,
				}},
				{kind: "pickup", home: a, member: aMember, want: map[models.HomeNumber]models.LineState{
					a: models.StateActive,
					b: models.StateActive,
				}},
			},
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				a: {{ID: aMember, Home: a, Name: "Ann"}},
				b: {{ID: bMember, Home: b, Name: "Bob"}},
			})
			rig.seedHomeNumber(t, a)
			rig.seedHomeNumber(t, b)
			ctx := context.Background()

			for i, step := range tc.steps {
				switch step.kind {
				case "dial":
					if _, err := rig.svc.Dial(ctx, step.home, step.member, step.target); err != nil {
						t.Fatalf("step %d dial: %v", i, err)
					}
				case "pickup":
					if _, err := rig.svc.Pickup(ctx, step.home, step.member); err != nil {
						t.Fatalf("step %d pickup: %v", i, err)
					}
				case "hangup":
					if _, err := rig.svc.Hangup(ctx, step.home, step.member); err != nil {
						t.Fatalf("step %d hangup: %v", i, err)
					}
				default:
					t.Fatalf("step %d: unknown kind %q", i, step.kind)
				}

				for home, want := range step.want {
					got, err := rig.svc.LineState(ctx, home)
					if err != nil {
						t.Fatalf("step %d LineState(%d): %v", i, home, err)
					}
					if !got.Valid() {
						t.Fatalf("step %d: home %d state %q is not a valid LineState", i, home, got)
					}
					if got != want {
						t.Fatalf("step %d: home %d state = %s, want %s", i, home, got, want)
					}
				}
			}
		})
	}
}

// onLineHas reports whether members contains a member with the given id.
func onLineHas(members []models.Member, id models.MemberID) bool {
	for _, m := range members {
		if m.ID == id {
			return true
		}
	}
	return false
}

// --- Step 5.1: room lifecycle + scoped per-participant admission -------------
//
// These tests cover task 5.1's additions to the call service: on pickup, BOTH
// the answering member and the remote caller are admitted to the callee's one
// room ("home-<number>") with distinct, scoped per-participant tokens; on
// last-participant hangup the room is closed; and a room/token failure reverts
// the line to Idle and surfaces a non-fatal ErrRoomUnavailable (graceful
// failure), leaving the machine clean for a retry.

// TestPickupAdmitsBothEndsWithScopedTokens covers Requirements 9.1, 9.2: a
// pickup ensures the callee's single room, mints a DISTINCT token for the
// answerer and for the remote caller, and delivers a JOIN_ROOM to each — the
// answerer in the callee home and the caller in the caller home — all scoped to
// the SAME room (home-<callee>). This proves per-participant tokens admit both
// ends to exactly one line.
func TestPickupAdmitsBothEndsWithScopedTokens(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const answerer = models.MemberID("m-callee")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: answerer, Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, answerer); err != nil {
		t.Fatalf("Pickup: %v", err)
	}

	wantRoom := "home-" + itoa(int(callee))

	// Both the answerer and the remote caller had a token minted for the
	// callee's room (two distinct participants).
	minted := rig.rooms.mintedFor(callee)
	if len(minted) != 2 {
		t.Fatalf("tokens minted for callee room = %d, want 2 (answerer + caller); got %+v", len(minted), minted)
	}
	identities := map[string]bool{}
	for _, m := range minted {
		identities[m.identity] = true
	}
	if !identities[string(answerer)] {
		t.Fatalf("no token minted for the answering member %q; minted %+v", answerer, minted)
	}
	// PR-E5: the caller's token is minted for the DIALING MEMBER's id, never
	// the shared synthetic per-home identity.
	if !identities["m-caller"] {
		t.Fatalf("no token minted for the dialing member %q; minted %+v", "m-caller", minted)
	}
	if identities[CallerParticipantIdentity(caller)] {
		t.Fatalf("caller token minted under synthetic identity %q, want the dialing member id", CallerParticipantIdentity(caller))
	}

	// The answerer is admitted in the callee home; the caller is admitted in
	// the caller home — BOTH to the same callee room.
	answererAdmits := rig.bcast.admitsFor(callee)
	if len(answererAdmits) != 1 {
		t.Fatalf("JOIN_ROOM to callee home = %d, want 1; got %+v", len(answererAdmits), answererAdmits)
	}
	if answererAdmits[0].identity != string(answerer) {
		t.Fatalf("callee JOIN_ROOM identity = %q, want %q", answererAdmits[0].identity, answerer)
	}
	if answererAdmits[0].room != wantRoom {
		t.Fatalf("callee JOIN_ROOM room = %q, want %q", answererAdmits[0].room, wantRoom)
	}
	if answererAdmits[0].token == "" {
		t.Fatalf("callee JOIN_ROOM carried an empty token")
	}

	callerAdmits := rig.bcast.admitsFor(caller)
	if len(callerAdmits) != 1 {
		t.Fatalf("JOIN_ROOM to caller home = %d, want 1; got %+v", len(callerAdmits), callerAdmits)
	}
	if callerAdmits[0].room != wantRoom {
		t.Fatalf("caller JOIN_ROOM room = %q, want %q (same room as answerer)", callerAdmits[0].room, wantRoom)
	}
	// PR-E5: the caller JOIN_ROOM is addressed to the dialing member id, so the
	// hub delivers it point-to-point to that member's connection only.
	if callerAdmits[0].identity != "m-caller" {
		t.Fatalf("caller JOIN_ROOM identity = %q, want the dialing member %q", callerAdmits[0].identity, "m-caller")
	}

	// The two participants received DISTINCT tokens (scoped per participant).
	if answererAdmits[0].token == callerAdmits[0].token {
		t.Fatalf("answerer and caller got the same token %q, want distinct per-participant tokens", answererAdmits[0].token)
	}

	// The peek left the dialing member for markPeerActive, which placed the
	// caller on its own home's on-the-line set and then consumed the entry.
	if _, ok := rig.svc.(*callService).peekDialingMember(caller); ok {
		t.Fatalf("dialing member still remembered after connect; markPeerActive should have taken it")
	}
	if set := onTheLineSetFor(t, rig.svc, caller); !set["m-caller"] {
		t.Fatalf("dialing member not on the caller home's on-the-line set after pickup: %+v", set)
	}
}

// TestPickupCallerIdentityFallback covers the defensive PR-E5 fallback: when no
// dialing member is remembered for the caller home, admitPickup admits the
// caller under the synthetic per-home identity (which the hub fans to the
// caller home). Dial always records the dialing member, so the entry is
// cleared directly to reach this path.
func TestPickupCallerIdentityFallback(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const answerer = models.MemberID("m-callee")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: answerer, Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	rig.svc.(*callService).forgetDialingMember(caller)

	if _, err := rig.svc.Pickup(ctx, callee, answerer); err != nil {
		t.Fatalf("Pickup: %v", err)
	}

	callerAdmits := rig.bcast.admitsFor(caller)
	if len(callerAdmits) != 1 {
		t.Fatalf("JOIN_ROOM to caller home = %d, want 1; got %+v", len(callerAdmits), callerAdmits)
	}
	want := CallerParticipantIdentity(caller)
	if callerAdmits[0].identity != want {
		t.Fatalf("fallback caller JOIN_ROOM identity = %q, want synthetic %q", callerAdmits[0].identity, want)
	}
	if !IsCallerParticipantIdentity(callerAdmits[0].identity) {
		t.Fatalf("fallback identity %q not recognized as a caller identity", callerAdmits[0].identity)
	}
}

// TestPickupRoomFailureRevertsToIdle covers Requirement 9.5 (graceful failure):
// when the room/token cannot be provisioned on pickup, the call service reverts
// BOTH ends of the call to Idle, closes the (unused) room, silences the bell,
// and returns a non-fatal ErrRoomUnavailable rather than wedging the line.
func TestPickupRoomFailureRevertsToIdle(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const answerer = models.MemberID("m-callee")

	tests := []struct {
		name  string
		setup func(rc *fakeRoomController)
	}{
		{
			name:  "room creation fails on pickup",
			setup: func(rc *fakeRoomController) { rc.ensureErr = errBoom },
		},
		{
			name:  "token mint fails on pickup",
			setup: func(rc *fakeRoomController) { rc.mintErr = errBoom },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				callee: {{ID: answerer, Home: callee, Name: "Al"}},
			})
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			// The dial-time room must succeed so the line reaches Ringing; the
			// failure is injected for the pickup-time admission.
			if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			tt.setup(rig.rooms)

			_, err := rig.svc.Pickup(ctx, callee, answerer)
			if !errors.Is(err, ErrRoomUnavailable) {
				t.Fatalf("Pickup err = %v, want ErrRoomUnavailable", err)
			}

			// Both ends reverted to Idle so the demo stays stable.
			if got := rig.lines.stateOf(callee); got != models.StateIdle {
				t.Fatalf("callee line = %s, want Idle after revert", got)
			}
			if got := rig.lines.stateOf(caller); got != models.StateIdle {
				t.Fatalf("caller line = %s, want Idle after revert", got)
			}
			// The bell was silenced on the callee browsers.
			if got := rig.bcast.stopRingsFor(callee); got < 1 {
				t.Fatalf("StopRing(callee) called %d times, want >= 1", got)
			}
			// The (unused) room was released.
			if got := rig.rooms.closedFor(callee); got != 1 {
				t.Fatalf("CloseRoom(callee) called %d times, want 1 on revert", got)
			}
		})
	}
}

// TestDialRoomFailureKeepsLinesIdle covers Requirement 9.5 for the dial path: a
// room failure at dial time leaves BOTH ends Idle (never Dialing/Ringing) and
// returns a non-fatal ErrRoomUnavailable, and no RING is fanned out.
func TestDialRoomFailureKeepsLinesIdle(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: "m-1", Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, callee)
	rig.rooms.ensureErr = errBoom
	ctx := context.Background()

	_, err := rig.svc.Dial(ctx, caller, "m-caller", callee)
	if !errors.Is(err, ErrRoomUnavailable) {
		t.Fatalf("Dial err = %v, want ErrRoomUnavailable", err)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s, want Idle (dial room failure)", got)
	}
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("callee line = %s, want Idle (dial room failure)", got)
	}
	if len(rig.bcast.rings) != 0 {
		t.Fatalf("unexpected RING events after dial room failure: %v", ringHomes(rig.bcast.rings))
	}
}

// TestHangupLastParticipantClosesRoom covers Requirements 9.3, 9.5: the last
// participant hanging up closes the room exactly once and returns both ends to
// Idle. It drives the full Dial -> Pickup -> Hangup so the teardown runs
// against real room state.
func TestHangupLastParticipantClosesRoom(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const answerer = models.MemberID("m-callee")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: answerer, Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, answerer); err != nil {
		t.Fatalf("Pickup: %v", err)
	}
	if _, err := rig.svc.Hangup(ctx, callee, answerer); err != nil {
		t.Fatalf("Hangup: %v", err)
	}

	if got := rig.rooms.closedFor(callee); got != 1 {
		t.Fatalf("CloseRoom(callee) called %d times, want 1 (last participant out)", got)
	}
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("callee line = %s, want Idle", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s, want Idle", got)
	}
}

// TestHangupCallerEndsCallForBothHomes covers PR-C1 / D-PR-C1: in a connected
// 2-party call (Home A dialed Home B, B answered -> both Active) with exactly
// one participant on EACH side, the CALLER (Home A) hanging up must END the
// call for BOTH homes — the call's room (the callee B's room) is closed exactly
// once and BOTH A and B return to Idle. This is the symmetric counterpart of
// TestHangupLastParticipantClosesRoom, which only exercises the ANSWERER
// hanging up. Before the fix the caller was never tracked on its own home's
// on-the-line set, so a caller hangup tore down the wrong home (or left B
// Active); this test reproduces that symptom and guards the fix.
func TestHangupCallerEndsCallForBothHomes(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")
	const answerer = models.MemberID("m-callee")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		caller: {{ID: callerMember, Home: caller, Name: "Ann"}},
		callee: {{ID: answerer, Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, caller)
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, callerMember, callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, answerer); err != nil {
		t.Fatalf("Pickup: %v", err)
	}
	// Precondition: both ends are Active.
	if got := rig.lines.stateOf(caller); got != models.StateActive {
		t.Fatalf("precondition: caller line = %s, want Active", got)
	}
	if got := rig.lines.stateOf(callee); got != models.StateActive {
		t.Fatalf("precondition: callee line = %s, want Active", got)
	}

	// The CALLER (Home A) hangs up. With no other participant on A's side, the
	// call is over for BOTH homes.
	view, err := rig.svc.Hangup(ctx, caller, callerMember)
	if err != nil {
		t.Fatalf("Hangup(caller): %v", err)
	}

	// BOTH ends return to Idle.
	if view.State != models.StateIdle {
		t.Fatalf("caller hangup view state = %s, want Idle", view.State)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s, want Idle", got)
	}
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("callee line = %s, want Idle (peer ended by caller hangup)", got)
	}
	// The CALL's room is the callee B's room; it is closed exactly once, and
	// the caller's home (which never owned a room) is NOT closed.
	if got := rig.rooms.closedFor(callee); got != 1 {
		t.Fatalf("CloseRoom(callee) called %d times, want 1 (the call's room)", got)
	}
	if got := rig.rooms.closedFor(caller); got != 0 {
		t.Fatalf("CloseRoom(caller) called %d times, want 0 (caller never owned a room)", got)
	}
	// Both ends' last broadcast CALL_STATE is Idle so both browsers leave the room.
	if s, ok := rig.bcast.lastCallState(caller); !ok || s != models.StateIdle {
		t.Fatalf("last CALL_STATE(caller) = %v (ok=%v), want Idle", s, ok)
	}
	if s, ok := rig.bcast.lastCallState(callee); !ok || s != models.StateIdle {
		t.Fatalf("last CALL_STATE(callee) = %v (ok=%v), want Idle", s, ok)
	}
}

// TestPartyLineCallerHangupWithHousematesStaysActive covers PR-C1's preserved
// party-line behavior from the CALLER's perspective AND the answering home's:
// with the caller A plus two members of Home B on the line, one B member
// hanging up keeps the call Active (room NOT closed) for the rest; only when
// the on-the-line set of a side truly empties does the call tear down. Here the
// caller A hanging up (A has no housemate on the line) ends the call for both.
func TestPartyLineBothSidesDrainTearsDownOnce(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")

	b1 := models.Member{ID: "m-b1", Home: callee, Name: "Al"}
	b2 := models.Member{ID: "m-b2", Home: callee, Name: "Bo"}

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		caller: {{ID: callerMember, Home: caller, Name: "Ann"}},
		callee: {b1, b2},
	})
	rig.seedHomeNumber(t, caller)
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, callerMember, callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	// Both B members get on the line (b1 answers, b2 joins the party line).
	if _, err := rig.svc.Pickup(ctx, callee, b1.ID); err != nil {
		t.Fatalf("Pickup(b1): %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, b2.ID); err != nil {
		t.Fatalf("Pickup(b2): %v", err)
	}

	// One B member drops: the other B member + caller remain, so the call stays
	// Active on both ends and the room is NOT closed.
	view, err := rig.svc.Hangup(ctx, callee, b1.ID)
	if err != nil {
		t.Fatalf("Hangup(b1): %v", err)
	}
	if view.State != models.StateActive {
		t.Fatalf("after b1 drop, view state = %s, want Active (b2 remains)", view.State)
	}
	if got := rig.lines.stateOf(callee); got != models.StateActive {
		t.Fatalf("after b1 drop, callee line = %s, want Active", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateActive {
		t.Fatalf("after b1 drop, caller line = %s, want Active (undisturbed)", got)
	}
	if got := rig.rooms.closedFor(callee); got != 0 {
		t.Fatalf("CloseRoom(callee) called %d times, want 0 (b2 remains)", got)
	}

	// Now the CALLER hangs up. A has no other participant on its side, so the
	// call is over for both ends: the room closes and both lines go Idle.
	last, err := rig.svc.Hangup(ctx, caller, callerMember)
	if err != nil {
		t.Fatalf("Hangup(caller): %v", err)
	}
	if last.State != models.StateIdle {
		t.Fatalf("after caller hangup, view state = %s, want Idle", last.State)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("after caller hangup, caller line = %s, want Idle", got)
	}
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("after caller hangup, callee line = %s, want Idle", got)
	}
	if got := rig.rooms.closedFor(callee); got != 1 {
		t.Fatalf("CloseRoom(callee) called %d times, want 1 (call torn down)", got)
	}
}

// errBoom is a generic low-level failure used to drive the room/token failure
// paths (the call service wraps it as ErrRoomUnavailable).
var errBoom = errors.New("livekit unavailable (test)")

// --- Step 7.2: dial edge cases + caller-hangs-up-during-ring ------------------
//
// These tests cover task 7.2 (Requirements 12.1–12.4): self-dial rejection,
// unknown-number rejection, and a hangup that arrives while the call is still
// ringing — from either end. In every case both ends must end up Idle and no
// line may be wedged. They reuse the shared fakes (fakeRoomController +
// recordingCallBroadcaster) so StopRing/CloseRoom invocations and line states
// can be asserted directly.

// TestDialOwnLineInUseRejected covers the shared-line lockout (PR-D1 /
// D-PR-D1), the backend belt-and-suspenders guard: a NEW outbound dial from a
// home whose OWN line is already non-Idle (a housemate is Dialing/Ringing/
// Active/Busy) is refused with ErrLineInUse and leaves ALL state untouched —
// the caller's line keeps its prior state, the callee's line stays Idle, no
// room is ensured, and no RING fans out. This is distinct from the callee-busy
// path (ErrLineBusy): here it is the CALLER's own shared line that is in use.
func TestDialOwnLineInUseRejected(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")

	// Every non-Idle state of the caller's own line must block a competing
	// outbound dial from a housemate.
	for _, ownState := range []models.LineState{
		models.StateDialing,
		models.StateRinging,
		models.StateActive,
		models.StateBusy,
	} {
		t.Run(string(ownState), func(t *testing.T) {
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				callee: {{ID: "m-callee", Home: callee, Name: "Bo"}},
			})
			rig.seedHomeNumber(t, caller)
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			// The caller's own shared line is already in use (a housemate moved
			// it off Idle). Seed it directly so the guard — not any prior dial —
			// is what rejects the competing dial.
			peer := callee
			if err := rig.lines.SaveLine(ctx, models.Line{
				Home:     caller,
				State:    ownState,
				PeerHome: &peer,
			}); err != nil {
				t.Fatalf("seed caller line: %v", err)
			}

			// A housemate tries to start a NEW outbound dial on the shared line.
			_, err := rig.svc.Dial(ctx, caller, callerMember, callee)
			if !errors.Is(err, ErrLineInUse) {
				t.Fatalf("Dial(own line %s) err = %v, want ErrLineInUse", ownState, err)
			}

			// The caller's own line is untouched — still exactly the in-use
			// state it held before the rejected dial (no Dialing/Busy churn).
			if got := rig.lines.stateOf(caller); got != ownState {
				t.Fatalf("caller line = %s, want %s (untouched by rejected dial)", got, ownState)
			}
			// The callee's line is never touched — it stays Idle (no partial
			// Ringing state, no room).
			if got := rig.lines.stateOf(callee); got != models.StateIdle {
				t.Fatalf("callee line = %s, want Idle (rejected dial leaves callee untouched)", got)
			}
			if got := rig.rooms.ensuredFor(callee); got != 0 {
				t.Fatalf("EnsureRoom(callee) called %d times, want 0 on line-in-use", got)
			}
			// No bell fans out — a rejected competing dial rings no one.
			if len(rig.bcast.rings) != 0 {
				t.Fatalf("unexpected RING events on line-in-use: %v", ringHomes(rig.bcast.rings))
			}
			// It must NOT be mis-classified as the callee being busy.
			if errors.Is(err, ErrLineBusy) {
				t.Fatalf("own-line-in-use dial was classified ErrLineBusy, want ErrLineInUse")
			}
		})
	}
}

// TestDialSelfRejected covers Requirement 12.1: a member dialing their own home
// is rejected with ErrSelfDial and the line stays Idle with no room reserved
// and no RING fanned out.
func TestDialSelfRejected(t *testing.T) {
	const home = models.HomeNumber(10001)
	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		home: {{ID: "m-self", Home: home, Name: "Al"}},
	})
	rig.seedHomeNumber(t, home)

	_, err := rig.svc.Dial(context.Background(), home, "m-self", home)
	if !errors.Is(err, ErrSelfDial) {
		t.Fatalf("Dial(self) err = %v, want ErrSelfDial", err)
	}
	// The line stays Idle — no Dialing, no Ringing.
	if got := rig.lines.stateOf(home); got != models.StateIdle {
		t.Fatalf("line = %s, want Idle (self-dial rejected)", got)
	}
	// No room was reserved and no bell was rung.
	if got := rig.rooms.ensuredFor(home); got != 0 {
		t.Fatalf("EnsureRoom(home) called %d times, want 0 on self-dial", got)
	}
	if len(rig.bcast.rings) != 0 {
		t.Fatalf("unexpected RING events on self-dial: %v", ringHomes(rig.bcast.rings))
	}
}

// TestDialUnknownNumberLeavesLineIdle covers Requirement 12.2: dialing a home
// that does not exist returns ErrNumberNotInService, leaves the caller's line
// Idle, and writes no partial state (no room reserved, no RING). This is the
// edge case's own 7.2 assertion, complementing the 4.4 skeleton test.
func TestDialUnknownNumberLeavesLineIdle(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const unknown = models.HomeNumber(54321)
	rig := newCallTestRig(t, nil)
	// Deliberately do NOT seed the target home.

	_, err := rig.svc.Dial(context.Background(), caller, "m-caller", unknown)
	if !errors.Is(err, ErrNumberNotInService) {
		t.Fatalf("Dial(unknown) err = %v, want ErrNumberNotInService", err)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s, want Idle (unknown number)", got)
	}
	if got := rig.lines.stateOf(unknown); got != models.StateIdle {
		t.Fatalf("unknown line = %s, want Idle (no partial state)", got)
	}
	if got := rig.rooms.ensuredFor(unknown); got != 0 {
		t.Fatalf("EnsureRoom(unknown) called %d times, want 0", got)
	}
	if len(rig.bcast.rings) != 0 {
		t.Fatalf("unexpected RING events on unknown number: %v", ringHomes(rig.bcast.rings))
	}
}

// TestHangupDuringRing covers Requirements 12.3 and 12.4 from BOTH ends:
//   - caller hangs up while dialing (callee still Ringing)
//   - callee sets the receiver back down while Ringing (caller still Dialing)
//
// In both cases the ringing callee's bell is silenced (StopRing), the unused
// room for the callee's line is released (CloseRoom), and BOTH ends return to
// Idle. After teardown the callee's line must be Idle so a SUBSEQUENT dial can
// ring it again (the stuck-line regression this task fixes).
func TestHangupDuringRing(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")
	const calleeMember = models.MemberID("m-callee")

	tests := []struct {
		name string
		// hangupHome/hangupMember identify who hangs up during the ring.
		hangupHome   models.HomeNumber
		hangupMember models.MemberID
	}{
		{
			name:         "caller abandons while dialing",
			hangupHome:   caller,
			hangupMember: callerMember,
		},
		{
			name:         "callee declines while ringing",
			hangupHome:   callee,
			hangupMember: calleeMember,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				caller: {{ID: callerMember, Home: caller, Name: "Al"}},
				callee: {{ID: calleeMember, Home: callee, Name: "Bo"}},
			})
			rig.seedHomeNumber(t, caller)
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			// Dial, leaving the caller Dialing and the callee Ringing.
			if _, err := rig.svc.Dial(ctx, caller, callerMember, callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			if got := rig.lines.stateOf(caller); got != models.StateDialing {
				t.Fatalf("precondition: caller line = %s, want Dialing", got)
			}
			if got := rig.lines.stateOf(callee); got != models.StateRinging {
				t.Fatalf("precondition: callee line = %s, want Ringing", got)
			}

			// Someone hangs up before the call is answered.
			view, err := rig.svc.Hangup(ctx, tt.hangupHome, tt.hangupMember)
			if err != nil {
				t.Fatalf("Hangup during ring: %v", err)
			}

			// Both ends return to Idle (12.4).
			if got := rig.lines.stateOf(caller); got != models.StateIdle {
				t.Fatalf("caller line = %s, want Idle after hangup-during-ring", got)
			}
			if got := rig.lines.stateOf(callee); got != models.StateIdle {
				t.Fatalf("callee line = %s, want Idle after hangup-during-ring", got)
			}
			if view.State != models.StateIdle {
				t.Fatalf("hangup view state = %s, want Idle", view.State)
			}

			// The mechanical bell was silenced on the callee browsers (12.3).
			if got := rig.bcast.stopRingsFor(callee); got < 1 {
				t.Fatalf("StopRing(callee) called %d times, want >= 1", got)
			}
			// The unused room for the callee's line was released (12.3).
			if got := rig.rooms.closedFor(callee); got != 1 {
				t.Fatalf("CloseRoom(callee) called %d times, want 1", got)
			}

			// Regression guard: with the callee back to Idle, a SUBSEQUENT dial
			// must ring it again rather than hit a busy/stuck line.
			if _, err := rig.svc.Dial(ctx, caller, callerMember, callee); err != nil {
				t.Fatalf("second Dial after teardown: %v", err)
			}
			if got := rig.lines.stateOf(callee); got != models.StateRinging {
				t.Fatalf("callee line = %s on second dial, want Ringing (not stuck/busy)", got)
			}
			if got := rig.lines.stateOf(caller); got != models.StateDialing {
				t.Fatalf("caller line = %s on second dial, want Dialing", got)
			}
		})
	}
}

// TestHangupIdleRejected asserts a hangup on an Idle line — a line with no call
// to end — is rejected with ErrNotActive and leaves the line untouched. (A Busy
// line is a DIFFERENT case: a busy caller hanging up returns Busy -> Idle per
// Req 11.6, covered by TestHangupBusyCallerReturnsIdle.)
func TestHangupIdleRejected(t *testing.T) {
	const home = models.HomeNumber(10001)
	rig := newCallTestRig(t, nil)

	_, err := rig.svc.Hangup(context.Background(), home, "m-1")
	if !errors.Is(err, ErrNotActive) {
		t.Fatalf("Hangup(idle) err = %v, want ErrNotActive", err)
	}
	if got := rig.lines.stateOf(home); got != models.StateIdle {
		t.Fatalf("line = %s, want Idle (unchanged)", got)
	}
}

// --- Step 6.1: party-line join and drop --------------------------------------
//
// These tests cover task 6.1 (Requirements 10.1–10.5): a present member of an
// Active home joins the existing room by picking up (without leaving Active and
// never classified Busy), the on-the-line set is maintained, hanging up removes
// only the dropping member while others keep the call Active, and the last
// participant out closes the room and returns the line to Idle. Every change to
// the participant set broadcasts the Who's_On_The_Line roster to BOTH ends of
// the call (the party-line house and the remote caller).

// onLineIDs projects a roster to a set of member ids for order-independent
// comparison.
func onLineIDs(members []models.Member) map[models.MemberID]bool {
	out := map[models.MemberID]bool{}
	for _, m := range members {
		out[m.ID] = true
	}
	return out
}

// TestPartyLineJoinStaysActive covers Requirements 10.1, 10.2, and 10.5: with a
// call already Active, each additional present member of the callee home that
// picks up JOINS the existing room — the line never leaves Active, the member
// is admitted to the SAME room, the on-the-line set grows, and the updated
// roster is pushed to both the callee house and the remote caller. The number
// of extra joiners is varied via a table so the party line is proven at 2 and 3
// housemates on the line.
func TestPartyLineJoinStaysActive(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	first := models.Member{ID: "m-first", Home: callee, Name: "Al"}
	joiners := []models.Member{
		{ID: "m-join-1", Home: callee, Name: "Bo"},
		{ID: "m-join-2", Home: callee, Name: "Cy"},
	}

	tests := []struct {
		name       string
		extraJoins int // how many housemates join after the first answer
	}{
		{name: "one additional joiner (two on the line)", extraJoins: 1},
		{name: "two additional joiners (three on the line)", extraJoins: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			present := append([]models.Member{first}, joiners[:tt.extraJoins]...)
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				callee: present,
			})
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			if _, err := rig.svc.Pickup(ctx, callee, first.ID); err != nil {
				t.Fatalf("first Pickup: %v", err)
			}

			wantRoom := "home-" + itoa(int(callee))
			wantOnLine := map[models.MemberID]bool{first.ID: true}

			for i := 0; i < tt.extraJoins; i++ {
				joiner := joiners[i]
				view, err := rig.svc.Pickup(ctx, callee, joiner.ID)
				if err != nil {
					t.Fatalf("join Pickup(%s): %v", joiner.ID, err)
				}

				// 10.2: the line stays Active across the join.
				if view.State != models.StateActive {
					t.Fatalf("join %d view state = %s, want Active", i, view.State)
				}
				if got := rig.lines.stateOf(callee); got != models.StateActive {
					t.Fatalf("join %d callee line = %s, want Active", i, got)
				}
				// The caller is undisturbed — still Active, never Busy.
				if got := rig.lines.stateOf(caller); got != models.StateActive {
					t.Fatalf("join %d caller line = %s, want Active (undisturbed)", i, got)
				}

				wantOnLine[joiner.ID] = true

				// The joiner was admitted to the SAME existing room.
				admits := rig.bcast.admitsFor(callee)
				var joinerAdmit *admitEvent
				for j := range admits {
					if admits[j].identity == string(joiner.ID) {
						joinerAdmit = &admits[j]
					}
				}
				if joinerAdmit == nil {
					t.Fatalf("join %d: no JOIN_ROOM admission for %s; admits=%+v", i, joiner.ID, admits)
				}
				if joinerAdmit.room != wantRoom {
					t.Fatalf("join %d: joiner admitted to room %q, want %q (same room reused)", i, joinerAdmit.room, wantRoom)
				}

				// 10.5 + PR-D3: the updated roster was pushed to BOTH ends, but
				// each home sees ONLY its OWN members. The callee home's panel
				// lists the callee members on the line; the caller home's panel
				// lists only the caller home's own member (the dialing member),
				// never the callee's members (the cross-home leak PR-D3 fixes).
				calleeRoster, ok := rig.bcast.lastOnTheLine(callee)
				if !ok {
					t.Fatalf("join %d: no ON_THE_LINE pushed to callee", i)
				}
				if got := onLineIDs(calleeRoster); !equalIDSets(got, wantOnLine) {
					t.Fatalf("join %d: callee roster ids = %v, want %v", i, got, wantOnLine)
				}
				callerRoster, ok := rig.bcast.lastOnTheLine(caller)
				if !ok {
					t.Fatalf("join %d: no ON_THE_LINE pushed to caller (Req 10.5 / PR-D3)", i)
				}
				wantCallerOnLine := map[models.MemberID]bool{"m-caller": true}
				if got := onLineIDs(callerRoster); !equalIDSets(got, wantCallerOnLine) {
					t.Fatalf("join %d: caller roster ids = %v, want %v (own members only, PR-D3)", i, got, wantCallerOnLine)
				}
			}

			// The room was ensured but NEVER closed while participants remain.
			if got := rig.rooms.closedFor(callee); got != 0 {
				t.Fatalf("CloseRoom(callee) called %d times mid-party-line, want 0", got)
			}
		})
	}
}

// TestPartyLineDropKeepsCallActive covers Requirement 10.4 and the last-out
// teardown (Req 10.4 tail): with three members on a party line, dropping one
// (and then a second) removes ONLY that member and keeps the call Active for
// the rest, pushing the shrunken roster to both ends each time; the room is
// closed and both lines return to Idle only when the LAST participant hangs up.
func TestPartyLineDropKeepsCallActive(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	m1 := models.Member{ID: "m-1", Home: callee, Name: "Al"}
	m2 := models.Member{ID: "m-2", Home: callee, Name: "Bo"}
	m3 := models.Member{ID: "m-3", Home: callee, Name: "Cy"}

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {m1, m2, m3},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	// Three housemates join the party line.
	for _, m := range []models.Member{m1, m2, m3} {
		if _, err := rig.svc.Pickup(ctx, callee, m.ID); err != nil {
			t.Fatalf("Pickup(%s): %v", m.ID, err)
		}
	}

	// First drop: m1 leaves, m2 and m3 remain on an Active call.
	view, err := rig.svc.Hangup(ctx, callee, m1.ID)
	if err != nil {
		t.Fatalf("Hangup(m1): %v", err)
	}
	if view.State != models.StateActive {
		t.Fatalf("after m1 drop, view state = %s, want Active", view.State)
	}
	if got := rig.lines.stateOf(callee); got != models.StateActive {
		t.Fatalf("after m1 drop, callee line = %s, want Active", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateActive {
		t.Fatalf("after m1 drop, caller line = %s, want Active (undisturbed)", got)
	}
	if onLineHas(view.OnTheLine, m1.ID) {
		t.Fatalf("after m1 drop, roster still contains m1: %v", view.OnTheLine)
	}
	wantAfterM1 := map[models.MemberID]bool{m2.ID: true, m3.ID: true}
	if got := onLineIDs(view.OnTheLine); !equalIDSets(got, wantAfterM1) {
		t.Fatalf("after m1 drop, roster ids = %v, want %v", got, wantAfterM1)
	}
	// The roster reached BOTH ends, but each home sees ONLY its OWN members
	// (PR-D3). The callee's own panel shows the remaining callee members; the
	// caller home's panel shows only its own dialing member, never the callee's
	// members.
	wantCallerRoster := map[models.MemberID]bool{"m-caller": true}
	if r, ok := rig.bcast.lastOnTheLine(caller); !ok || !equalIDSets(onLineIDs(r), wantCallerRoster) {
		t.Fatalf("after m1 drop, caller roster = %v (ok=%v), want %v (own members only, PR-D3)", r, ok, wantCallerRoster)
	}
	// No teardown while participants remain.
	if got := rig.rooms.closedFor(callee); got != 0 {
		t.Fatalf("CloseRoom(callee) called %d times, want 0 (participants remain)", got)
	}

	// Second drop: m2 leaves, only m3 remains — still Active.
	if _, err := rig.svc.Hangup(ctx, callee, m2.ID); err != nil {
		t.Fatalf("Hangup(m2): %v", err)
	}
	if got := rig.lines.stateOf(callee); got != models.StateActive {
		t.Fatalf("after m2 drop, callee line = %s, want Active", got)
	}
	if got := rig.rooms.closedFor(callee); got != 0 {
		t.Fatalf("CloseRoom(callee) called %d times, want 0 (m3 remains)", got)
	}

	// Last out: m3 hangs up. The room closes and BOTH ends return to Idle.
	last, err := rig.svc.Hangup(ctx, callee, m3.ID)
	if err != nil {
		t.Fatalf("Hangup(m3): %v", err)
	}
	if last.State != models.StateIdle {
		t.Fatalf("after last drop, view state = %s, want Idle", last.State)
	}
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("after last drop, callee line = %s, want Idle", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("after last drop, caller line = %s, want Idle", got)
	}
	if got := rig.rooms.closedFor(callee); got != 1 {
		t.Fatalf("CloseRoom(callee) called %d times, want 1 (last participant out)", got)
	}
	if len(last.OnTheLine) != 0 {
		t.Fatalf("after last drop, roster = %v, want empty", last.OnTheLine)
	}
}

// TestPartyLinePickupNeverBusy covers Requirement 10.1 / 11.5: a present member
// picking up an already-Active line is admitted to the existing call and is
// NEVER classified Busy, regardless of how many are already on the line.
func TestPartyLinePickupNeverBusy(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	m1 := models.Member{ID: "m-1", Home: callee, Name: "Al"}
	m2 := models.Member{ID: "m-2", Home: callee, Name: "Bo"}

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		callee: {m1, m2},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, m1.ID); err != nil {
		t.Fatalf("first Pickup: %v", err)
	}

	// The housemate picks up the Active line: must be a party-line join, not a
	// busy result, and the returned error must never be ErrLineBusy.
	view, err := rig.svc.Pickup(ctx, callee, m2.ID)
	if err != nil {
		t.Fatalf("party-line Pickup: %v", err)
	}
	if errors.Is(err, ErrLineBusy) {
		t.Fatalf("party-line pickup was classified Busy, want a join")
	}
	if view.State != models.StateActive {
		t.Fatalf("party-line pickup view state = %s, want Active (never Busy)", view.State)
	}
	if !onLineHas(view.OnTheLine, m2.ID) {
		t.Fatalf("joiner %s not on the line: %v", m2.ID, view.OnTheLine)
	}
}

// equalIDSets reports whether two member-id sets are equal.
func equalIDSets(a, b map[models.MemberID]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if !b[id] {
			return false
		}
	}
	return true
}

// --- Step 6.3: party-line join reuses the room + never-busy, and drain closes
// the room exactly once ------------------------------------------------------
//
// Task 6.1 pinned the join/drop behavior with focused tests. These two
// table-driven tests close task 6.3's named requirement set by sweeping the
// party size and asserting the two properties 6.3 calls out explicitly:
//
//   1. Every present-member pickup against an ALREADY-Active line joins the ONE
//      EXISTING room (the same "home-<number>" room is reused for every joiner,
//      no new room is minted, and the room is never torn down while anyone is on
//      the line) and is NEVER classified Busy — the Pickup neither returns
//      ErrLineBusy nor parks the line in StateBusy (Req 10.1, 10.2, 11.5).
//   2. A join/drop sequence that drains the on-the-line set closes the room
//      EXACTLY ONCE and returns both ends of the call to Idle (Req 10.4).
//
// They reuse the shared fakes/helpers (newCallTestRig, fakeRoomController's
// room-name convention and closedFor counter, onLineIDs/equalIDSets) rather
// than re-deriving them, and vary the party size via a table where 6.1's tests
// fixed it.

// TestPartyLineJoinsReuseExistingRoomNeverBusy covers Requirements 10.1, 10.2,
// and 11.5: with a call Active, each additional present member of the callee
// home that picks up JOINS the single existing room ("home-<callee>") — the
// same room name is reused for every join, no joiner is ever classified Busy,
// the line never leaves Active, and the room is never closed while participants
// remain. The number of housemates joining the Active line is swept via a table
// so the property holds for a 2-, 3-, and 4-member party line.
func TestPartyLineJoinsReuseExistingRoomNeverBusy(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	// A deep enough bench of present housemates to sweep several party sizes.
	bench := []models.Member{
		{ID: "m-1", Home: callee, Name: "Al"},
		{ID: "m-2", Home: callee, Name: "Bo"},
		{ID: "m-3", Home: callee, Name: "Cy"},
		{ID: "m-4", Home: callee, Name: "Di"},
	}

	tests := []struct {
		name string
		// onLine is the total number of housemates who end up on the party
		// line: one answers the ring, the rest join the already-Active line.
		onLine int
	}{
		{name: "two on the line (one joins the active line)", onLine: 2},
		{name: "three on the line (two join the active line)", onLine: 3},
		{name: "four on the line (three join the active line)", onLine: 4},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			present := append([]models.Member(nil), bench[:tt.onLine]...)
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				callee: present,
			})
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			// The one room every participant must share. The fake room
			// controller returns this deterministic name from EnsureRoom, so a
			// joiner admitted to this exact name proves the existing room was
			// reused rather than a new room minted.
			wantRoom := "home-" + itoa(int(callee))

			if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			// The first housemate answers the ring (Ringing -> Active).
			if _, err := rig.svc.Pickup(ctx, callee, present[0].ID); err != nil {
				t.Fatalf("answer Pickup(%s): %v", present[0].ID, err)
			}

			wantOnLine := map[models.MemberID]bool{present[0].ID: true}

			// Every remaining housemate picks up the ALREADY-Active line: each
			// must JOIN the existing room and must never be classified Busy.
			for _, joiner := range present[1:] {
				view, err := rig.svc.Pickup(ctx, callee, joiner.ID)
				if err != nil {
					t.Fatalf("join Pickup(%s): %v", joiner.ID, err)
				}
				// 11.5: a housemate joining the Active line is never Busy —
				// neither a busy error nor a Busy line state.
				if errors.Is(err, ErrLineBusy) {
					t.Fatalf("join Pickup(%s) classified Busy, want a join", joiner.ID)
				}
				// 10.2: the line stays Active across every join, on both ends.
				if view.State != models.StateActive {
					t.Fatalf("join Pickup(%s) view state = %s, want Active", joiner.ID, view.State)
				}
				if got := rig.lines.stateOf(callee); got != models.StateActive {
					t.Fatalf("after join %s, callee line = %s, want Active (never Busy)", joiner.ID, got)
				}
				if got := rig.lines.stateOf(caller); got != models.StateActive {
					t.Fatalf("after join %s, caller line = %s, want Active (undisturbed, never Busy)", joiner.ID, got)
				}

				// 10.1: the joiner was admitted to the ONE existing room — the
				// same "home-<callee>" name, proving room reuse (no new room).
				admits := rig.bcast.admitsFor(callee)
				var joinerAdmit *admitEvent
				for i := range admits {
					if admits[i].identity == string(joiner.ID) {
						joinerAdmit = &admits[i]
					}
				}
				if joinerAdmit == nil {
					t.Fatalf("no JOIN_ROOM admission for joiner %s; admits=%+v", joiner.ID, admits)
				}
				if joinerAdmit.room != wantRoom {
					t.Fatalf("joiner %s admitted to room %q, want %q (existing room reused)", joiner.ID, joinerAdmit.room, wantRoom)
				}

				wantOnLine[joiner.ID] = true
				// The grown roster reached BOTH ends, but each home sees ONLY
				// its OWN members (PR-D3). The callee's own panel lists every
				// callee member on the line; the caller home's panel lists only
				// its own dialing member — never the callee's members.
				calleeRoster, ok := rig.bcast.lastOnTheLine(callee)
				if !ok || !equalIDSets(onLineIDs(calleeRoster), wantOnLine) {
					t.Fatalf("after join %s, callee roster = %v (ok=%v), want %v", joiner.ID, calleeRoster, ok, wantOnLine)
				}
				wantCallerRoster := map[models.MemberID]bool{"m-caller": true}
				callerRoster, ok := rig.bcast.lastOnTheLine(caller)
				if !ok || !equalIDSets(onLineIDs(callerRoster), wantCallerRoster) {
					t.Fatalf("after join %s, caller roster = %v (ok=%v), want %v (own members only, PR-D3)", joiner.ID, callerRoster, ok, wantCallerRoster)
				}
			}

			// Every admission into the callee's line (answerer + each joiner)
			// targeted the SAME room — the one existing room was reused for the
			// whole party line, never a per-join room.
			for _, a := range rig.bcast.admitsFor(callee) {
				if a.room != wantRoom {
					t.Fatalf("admission for %s used room %q, want %q (single shared room)", a.identity, a.room, wantRoom)
				}
			}
			// The room is never torn down while participants remain on the line.
			if got := rig.rooms.closedFor(callee); got != 0 {
				t.Fatalf("CloseRoom(callee) called %d times mid-party-line, want 0", got)
			}
		})
	}
}

// TestPartyLineDrainClosesRoomOnceReturnsIdle covers Requirement 10.4: once a
// party line is up, members hanging up one at a time keep the call Active until
// the LAST one leaves; when the on-the-line set empties, the room is closed
// EXACTLY ONCE and BOTH ends of the call return to Idle. The party size is swept
// via a table so the drain-to-empty property holds whether 2, 3, or 4 members
// were on the line.
func TestPartyLineDrainClosesRoomOnceReturnsIdle(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	bench := []models.Member{
		{ID: "m-1", Home: callee, Name: "Al"},
		{ID: "m-2", Home: callee, Name: "Bo"},
		{ID: "m-3", Home: callee, Name: "Cy"},
		{ID: "m-4", Home: callee, Name: "Di"},
	}

	tests := []struct {
		name   string
		onLine int
	}{
		{name: "drain a two-member party line", onLine: 2},
		{name: "drain a three-member party line", onLine: 3},
		{name: "drain a four-member party line", onLine: 4},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			members := append([]models.Member(nil), bench[:tt.onLine]...)
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				callee: members,
			})
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			// The whole house picks up — one answers, the rest join.
			for _, m := range members {
				if _, err := rig.svc.Pickup(ctx, callee, m.ID); err != nil {
					t.Fatalf("Pickup(%s): %v", m.ID, err)
				}
			}

			// Drop every member but the last: each drop removes only that
			// member and leaves the call Active with the room still open.
			for i := 0; i < len(members)-1; i++ {
				dropped := members[i]
				view, err := rig.svc.Hangup(ctx, callee, dropped.ID)
				if err != nil {
					t.Fatalf("Hangup(%s): %v", dropped.ID, err)
				}
				if view.State != models.StateActive {
					t.Fatalf("after dropping %s, view state = %s, want Active (others remain)", dropped.ID, view.State)
				}
				if got := rig.lines.stateOf(callee); got != models.StateActive {
					t.Fatalf("after dropping %s, callee line = %s, want Active", dropped.ID, got)
				}
				if got := rig.lines.stateOf(caller); got != models.StateActive {
					t.Fatalf("after dropping %s, caller line = %s, want Active (undisturbed)", dropped.ID, got)
				}
				// The dropped member is off the roster; the rest remain.
				remaining := map[models.MemberID]bool{}
				for _, r := range members[i+1:] {
					remaining[r.ID] = true
				}
				if got := onLineIDs(view.OnTheLine); !equalIDSets(got, remaining) {
					t.Fatalf("after dropping %s, roster = %v, want %v", dropped.ID, got, remaining)
				}
				// No teardown while anyone is still on the line.
				if got := rig.rooms.closedFor(callee); got != 0 {
					t.Fatalf("CloseRoom(callee) called %d times with %d still on the line, want 0", got, len(members)-1-i)
				}
			}

			// The last participant hangs up: the on-the-line set empties, so the
			// room is closed EXACTLY ONCE and BOTH ends return to Idle (10.4).
			last := members[len(members)-1]
			view, err := rig.svc.Hangup(ctx, callee, last.ID)
			if err != nil {
				t.Fatalf("Hangup(last %s): %v", last.ID, err)
			}
			if view.State != models.StateIdle {
				t.Fatalf("after last drop, view state = %s, want Idle", view.State)
			}
			if len(view.OnTheLine) != 0 {
				t.Fatalf("after last drop, roster = %v, want empty", view.OnTheLine)
			}
			if got := rig.lines.stateOf(callee); got != models.StateIdle {
				t.Fatalf("after last drop, callee line = %s, want Idle", got)
			}
			if got := rig.lines.stateOf(caller); got != models.StateIdle {
				t.Fatalf("after last drop, caller line = %s, want Idle (peer returned)", got)
			}
			if got := rig.rooms.closedFor(callee); got != 1 {
				t.Fatalf("CloseRoom(callee) called %d times draining the party line, want exactly 1", got)
			}
		})
	}
}

// --- Step 7.4: single-line rule, busy classification, and dial edge cases ----
//
// Task 7.4 (Requirements 8.1, 9.1, 11.1, 11.2, 11.3, 11.4, 12.1, 12.2,
// 12.3, 12.4) closes out the single-line invariant with two table-driven
// suites:
//
//   1. TestDialEdgeCasesTableDriven — a single table folds the three dial edge
//      cases 7.2 implemented (self-dial rejection 12.1, unknown-number 12.2,
//      caller-hangs-up-during-ring from either end 12.3/12.4) so every edge
//      leaves BOTH ends Idle with no wedged line. The 7.2 focused tests pin
//      each edge individually; this proves them as one uniform table.
//   2. TestSingleLineRuleMultiHome — dial/pickup/hangup sequences spanning
//      three homes assert the core invariant (Req 11.1–11.4, 8.1, 9.1): a
//      home's one line is owned by at most one DISTINCT active call at a time,
//      a competing dial to a busy line is classified Busy (ErrLineBusy + a Busy
//      CallView) WITHOUT disturbing the existing call, and the busy caller
//      returning Busy -> Idle on hangup (Req 11.6) frees them to dial again.
//
// All suites reuse the shared fakes/helpers (newCallTestRig, the room-name
// convention, onLineHas) rather than re-deriving them.

// TestDialEdgeCasesTableDriven covers Requirements 12.1–12.4 as one table: each
// row drives a dial edge case end to end and asserts the resulting line states
// on every involved home, the sentinel error (where one is expected), and that
// no line is left wedged. The caller-hangs-up-during-ring rows exercise BOTH
// ends (caller abandons while Dialing, callee declines while Ringing) and, for
// the hangup rows, assert the ring bell was silenced and the unused room
// released — the signaling side-effects 12.3 calls out.
func TestDialEdgeCasesTableDriven(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")
	const calleeMember = models.MemberID("m-callee")

	tests := []struct {
		name string
		// dialTarget selects the callee for the dial: "callee", "self" (dial
		// own home), or "unknown" (a home that was never seeded).
		dialTarget string
		// wantDialErr is the sentinel the dial must return (nil when the dial
		// should succeed and leave the line Ringing/Dialing for a later hangup).
		wantDialErr error
		// hangupDuringRing, when set, performs a hangup after a successful dial
		// to drive the caller-hangs-up-during-ring path from the named end.
		hangupDuringRing models.HomeNumber
		hangupMember     models.MemberID
		// wantStates is the expected line state per home at the end of the row.
		wantStates map[models.HomeNumber]models.LineState
		// wantStopRingCallee / wantCloseCallee assert the ring teardown
		// side-effects for the hangup-during-ring rows.
		wantStopRingCallee bool
		wantCloseCallee    bool
	}{
		{
			// 12.1: a member dialing their OWN home is rejected and the line
			// stays Idle — no Dialing, no Ringing, no self-ring.
			name:        "self-dial rejected, line stays Idle",
			dialTarget:  "self",
			wantDialErr: ErrSelfDial,
			wantStates: map[models.HomeNumber]models.LineState{
				caller: models.StateIdle,
			},
		},
		{
			// 12.2: an unknown number is not in service; the caller's line
			// stays Idle with no partial state on either home.
			name:        "unknown number not in service, line stays Idle",
			dialTarget:  "unknown",
			wantDialErr: ErrNumberNotInService,
			wantStates: map[models.HomeNumber]models.LineState{
				caller: models.StateIdle,
			},
		},
		{
			// 12.3/12.4: the caller abandons while the callee is still ringing;
			// both ends return to Idle, the bell is silenced and the unused
			// room released.
			name:               "caller abandons while dialing returns both to Idle",
			dialTarget:         "callee",
			hangupDuringRing:   caller,
			hangupMember:       callerMember,
			wantStopRingCallee: true,
			wantCloseCallee:    true,
			wantStates: map[models.HomeNumber]models.LineState{
				caller: models.StateIdle,
				callee: models.StateIdle,
			},
		},
		{
			// 12.3/12.4: the callee sets the receiver back down while ringing;
			// the symmetric cleanup returns both ends to Idle.
			name:               "callee declines while ringing returns both to Idle",
			dialTarget:         "callee",
			hangupDuringRing:   callee,
			hangupMember:       calleeMember,
			wantStopRingCallee: true,
			wantCloseCallee:    true,
			wantStates: map[models.HomeNumber]models.LineState{
				caller: models.StateIdle,
				callee: models.StateIdle,
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				caller: {{ID: callerMember, Home: caller, Name: "Al"}},
				callee: {{ID: calleeMember, Home: callee, Name: "Bo"}},
			})
			rig.seedHomeNumber(t, caller)
			rig.seedHomeNumber(t, callee)
			ctx := context.Background()

			var target models.HomeNumber
			switch tt.dialTarget {
			case "self":
				target = caller
			case "unknown":
				target = models.HomeNumber(54321) // deliberately never seeded
			default:
				target = callee
			}

			_, err := rig.svc.Dial(ctx, caller, callerMember, target)
			if tt.wantDialErr != nil {
				if !errors.Is(err, tt.wantDialErr) {
					t.Fatalf("Dial err = %v, want %v", err, tt.wantDialErr)
				}
			} else if err != nil {
				t.Fatalf("Dial: unexpected err %v", err)
			}

			// Drive the hangup-during-ring path when the row asks for it.
			if tt.hangupDuringRing != 0 {
				view, herr := rig.svc.Hangup(ctx, tt.hangupDuringRing, tt.hangupMember)
				if herr != nil {
					t.Fatalf("Hangup during ring: %v", herr)
				}
				if view.State != models.StateIdle {
					t.Fatalf("hangup view state = %s, want Idle", view.State)
				}
			}

			// Every involved home ends in the expected, valid state.
			for home, want := range tt.wantStates {
				got := rig.lines.stateOf(home)
				if !got.Valid() {
					t.Fatalf("home %d state %q is not a valid LineState", home, got)
				}
				if got != want {
					t.Fatalf("home %d state = %s, want %s", home, got, want)
				}
			}

			// Ring teardown side-effects for the hangup-during-ring rows.
			if tt.wantStopRingCallee {
				if got := rig.bcast.stopRingsFor(callee); got < 1 {
					t.Fatalf("StopRing(callee) called %d times, want >= 1", got)
				}
			}
			if tt.wantCloseCallee {
				if got := rig.rooms.closedFor(callee); got != 1 {
					t.Fatalf("CloseRoom(callee) called %d times, want 1", got)
				}
			}

			// A rejected dial must never ring anyone (no partial state).
			if tt.wantDialErr == ErrSelfDial || tt.wantDialErr == ErrNumberNotInService {
				if len(rig.bcast.rings) != 0 {
					t.Fatalf("rejected dial fanned out RING events: %v", ringHomes(rig.bcast.rings))
				}
			}
		})
	}
}

// TestSingleLineRuleMultiHome covers Requirements 11.1, 11.2, 11.3, 11.4, 8.1,
// and 9.1: dial/pickup/hangup sequences spanning THREE homes assert the
// single-line invariant — a home's one line is owned by at most one DISTINCT
// active call at a time, a competing dial to a busy line is classified Busy
// (ErrLineBusy + a Busy CallView) while the existing call is left entirely
// undisturbed, and the busy caller returns Busy -> Idle on hangup so they can
// dial again. Each row scripts a sequence and checkpoints line states + the
// busy error/view after the competing step.
func TestSingleLineRuleMultiHome(t *testing.T) {
	const a = models.HomeNumber(10001)
	const b = models.HomeNumber(10002)
	const c = models.HomeNumber(10003)
	const aMember = models.MemberID("m-a")
	const bMember = models.MemberID("m-b")
	const cMember = models.MemberID("m-c")

	tests := []struct {
		name string
		// run performs the sequence up to the competing dial and returns the
		// competing dial's view+err plus the home that fired the competing dial
		// and the busy caller that should later free itself on hangup.
		run func(t *testing.T, rig *callTestRig, ctx context.Context) (view CallView, busyCaller models.HomeNumber, ensuresBeforeBusy int, err error)
		// wantAfterBusy is the expected state per home immediately after the
		// competing (busy) dial — the existing call MUST be undisturbed.
		wantAfterBusy map[models.HomeNumber]models.LineState
	}{
		{
			// B and A are on an Active call. C dials B — B's one line is
			// already owned by the B<->A call, so C is classified Busy. The
			// A<->B call is left Active and undisturbed (11.3, 11.4).
			name: "competing dial to an Active line is Busy, existing call undisturbed",
			run: func(t *testing.T, rig *callTestRig, ctx context.Context) (CallView, models.HomeNumber, int, error) {
				if _, err := rig.svc.Dial(ctx, a, aMember, b); err != nil {
					t.Fatalf("A dials B: %v", err)
				}
				if _, err := rig.svc.Pickup(ctx, b, bMember); err != nil {
					t.Fatalf("B picks up: %v", err)
				}
				before := rig.rooms.ensuredFor(b)
				view, err := rig.svc.Dial(ctx, c, cMember, b)
				return view, c, before, err
			},
			wantAfterBusy: map[models.HomeNumber]models.LineState{
				a: models.StateActive, // undisturbed
				b: models.StateActive, // undisturbed — still owned by A<->B
				c: models.StateBusy,   // competing caller parked Busy
			},
		},
		{
			// A is dialing B (B ringing, not yet answered). C dials B anyway —
			// B's line is already owned (Ringing) by the A<->B setup, so C is
			// Busy. A stays Dialing and B stays Ringing (11.1/11.2: the line is
			// owned from the moment the call is being set up).
			name: "competing dial to a Ringing line is Busy, setup undisturbed",
			run: func(t *testing.T, rig *callTestRig, ctx context.Context) (CallView, models.HomeNumber, int, error) {
				if _, err := rig.svc.Dial(ctx, a, aMember, b); err != nil {
					t.Fatalf("A dials B: %v", err)
				}
				before := rig.rooms.ensuredFor(b)
				view, err := rig.svc.Dial(ctx, c, cMember, b)
				return view, c, before, err
			},
			wantAfterBusy: map[models.HomeNumber]models.LineState{
				a: models.StateDialing, // undisturbed
				b: models.StateRinging, // undisturbed — still owned by A<->B setup
				c: models.StateBusy,    // competing caller parked Busy
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
				a: {{ID: aMember, Home: a, Name: "Ann"}},
				b: {{ID: bMember, Home: b, Name: "Bob"}},
				c: {{ID: cMember, Home: c, Name: "Cat"}},
			})
			rig.seedHomeNumber(t, a)
			rig.seedHomeNumber(t, b)
			rig.seedHomeNumber(t, c)
			ctx := context.Background()

			view, busyCaller, ensuresBeforeBusy, err := tt.run(t, rig, ctx)

			// 11.3: the competing dial is classified Busy — both the sentinel
			// error and a Busy CallView.
			if !errors.Is(err, ErrLineBusy) {
				t.Fatalf("competing dial err = %v, want ErrLineBusy", err)
			}
			if view.State != models.StateBusy {
				t.Fatalf("competing dial view state = %s, want Busy", view.State)
			}

			// 11.1/11.2/11.4: every home is in the expected, valid state — the
			// existing call is undisturbed and at most ONE distinct call owns
			// the contested line.
			for home, want := range tt.wantAfterBusy {
				got := rig.lines.stateOf(home)
				if !got.Valid() {
					t.Fatalf("home %d state %q is not a valid LineState", home, got)
				}
				if got != want {
					t.Fatalf("home %d state = %s, want %s", home, got, want)
				}
			}

			// A busy caller never reserves the contested room: the competing
			// dial must not add a single EnsureRoom(B) beyond those the existing
			// call already made (dial + pickup). Comparing against the snapshot
			// taken just before the busy dial isolates the busy path from the
			// legitimate call's own room lifecycle.
			if got := rig.rooms.ensuredFor(b); got != ensuresBeforeBusy {
				t.Fatalf("EnsureRoom(B) went from %d to %d across the busy dial, want unchanged (busy caller reserves no room)", ensuresBeforeBusy, got)
			}

			// 11.6: the busy caller hanging up returns Busy -> Idle so they can
			// dial again, and the existing call on the contested line is still
			// undisturbed.
			if _, err := rig.svc.Hangup(ctx, busyCaller, cMember); err != nil {
				t.Fatalf("busy caller Hangup: %v", err)
			}
			if got := rig.lines.stateOf(busyCaller); got != models.StateIdle {
				t.Fatalf("busy caller line = %s after hangup, want Idle (Req 11.6)", got)
			}
		})
	}
}

// TestHangupBusyCallerReturnsIdle covers Requirement 11.6 as a focused case: a
// caller parked in Busy after dialing an occupied line hangs up and returns
// Busy -> Idle, without touching the undisturbed call on the contested line.
// (Referenced from TestHangupIdleRejected's note as the Busy-line counterpart.)
func TestHangupBusyCallerReturnsIdle(t *testing.T) {
	const a = models.HomeNumber(10001)
	const b = models.HomeNumber(10002)
	const c = models.HomeNumber(10003)

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		a: {{ID: "m-a", Home: a, Name: "Ann"}},
		b: {{ID: "m-b", Home: b, Name: "Bob"}},
		c: {{ID: "m-c", Home: c, Name: "Cat"}},
	})
	rig.seedHomeNumber(t, a)
	rig.seedHomeNumber(t, b)
	rig.seedHomeNumber(t, c)
	ctx := context.Background()

	// A and B are on an Active call.
	if _, err := rig.svc.Dial(ctx, a, "m-a", b); err != nil {
		t.Fatalf("A dials B: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, b, "m-b"); err != nil {
		t.Fatalf("B picks up: %v", err)
	}

	// C dials B and gets a busy signal (parked Busy).
	busyView, err := rig.svc.Dial(ctx, c, "m-c", b)
	if !errors.Is(err, ErrLineBusy) {
		t.Fatalf("C dial err = %v, want ErrLineBusy", err)
	}
	if busyView.State != models.StateBusy {
		t.Fatalf("C view state = %s, want Busy", busyView.State)
	}

	// C hangs up: Busy -> Idle.
	idle, err := rig.svc.Hangup(ctx, c, "m-c")
	if err != nil {
		t.Fatalf("busy caller Hangup: %v", err)
	}
	if idle.State != models.StateIdle {
		t.Fatalf("busy caller hangup view = %s, want Idle", idle.State)
	}
	if got := rig.lines.stateOf(c); got != models.StateIdle {
		t.Fatalf("C line = %s, want Idle (Req 11.6)", got)
	}

	// The A<->B call is entirely undisturbed by C's busy dial and hangup.
	if got := rig.lines.stateOf(a); got != models.StateActive {
		t.Fatalf("A line = %s, want Active (undisturbed)", got)
	}
	if got := rig.lines.stateOf(b); got != models.StateActive {
		t.Fatalf("B line = %s, want Active (undisturbed)", got)
	}
	// The contested room was never closed by C's busy dial/hangup.
	if got := rig.rooms.closedFor(b); got != 0 {
		t.Fatalf("CloseRoom(B) called %d times, want 0 (busy caller never owns the room)", got)
	}
}

// --- Ring-out → answering machine (task 8.2) --------------------------------

// manualRingTimer is a ringTimer whose firing the test controls. The call
// service builds one via the injected factory; the test captures it and calls
// fire() to simulate the ring timeout deterministically (no wall-clock wait).
// Stop records that the timer was cancelled and prevents a later fire.
type manualRingTimer struct {
	mu      sync.Mutex
	fn      func()
	stopped bool
}

func (t *manualRingTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	already := t.stopped
	t.stopped = true
	return !already
}

// fire runs the timer callback unless it was already stopped. It returns
// whether the callback ran so a test can assert a cancelled timer never fires.
func (t *manualRingTimer) fire() bool {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return false
	}
	t.mu.Unlock()
	t.fn()
	return true
}

// fakeMachineRouter records StartVoicemail so the call service's ring-out
// wiring can be asserted without the real MachineService. It hands out a
// deterministic token per call.
type fakeMachineRouter struct {
	mu       sync.Mutex
	started  []voicemailStart
	startErr error
}

type voicemailStart struct {
	callee       models.HomeNumber
	callerHome   models.HomeNumber
	callerMember models.MemberID
}

func (f *fakeMachineRouter) StartVoicemail(_ context.Context, callee, callerHome models.HomeNumber, callerMember models.MemberID) (VoicemailOffer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return VoicemailOffer{}, f.startErr
	}
	f.started = append(f.started, voicemailStart{callee: callee, callerHome: callerHome, callerMember: callerMember})
	return VoicemailOffer{
		Token:       "vm-token-" + itoa(len(f.started)),
		CalleeHome:  callee,
		MaxSeconds:  models.MaxMessageSeconds,
		HasGreeting: true,
	}, nil
}

func (f *fakeMachineRouter) startedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.started)
}

// ringOutRig wires a CallService with a manual ring timer and a fake machine
// router so the ring-out path is driven deterministically.
type ringOutRig struct {
	svc     *callService
	lines   *fakeLineStore
	homes   *fakeHomeStore
	rooms   *fakeRoomController
	bcast   *recordingCallBroadcaster
	machine *fakeMachineRouter
	timers  []*manualRingTimer
	tmu     sync.Mutex
}

// newRingOutRig builds the rig. present maps each home to its present members.
func newRingOutRig(t *testing.T, present map[models.HomeNumber][]models.Member) *ringOutRig {
	t.Helper()
	lines := newFakeLineStore()
	homes := newFakeHomeStore()
	rooms := &fakeRoomController{}
	bcast := &recordingCallBroadcaster{}
	machine := &fakeMachineRouter{}
	rig := &ringOutRig{lines: lines, homes: homes, rooms: rooms, bcast: bcast, machine: machine}
	svc := newCallService(lines, homes, rooms,
		WithPresenceLookup(&fakePresence{byHome: present}),
		WithCallBroadcaster(bcast),
		WithMachineRouter(machine),
		WithRingTimeout(20*time.Second),
		withRingTimer(func(_ time.Duration, fn func()) ringTimer {
			t := &manualRingTimer{fn: fn}
			rig.tmu.Lock()
			rig.timers = append(rig.timers, t)
			rig.tmu.Unlock()
			return t
		}),
	)
	rig.svc = svc
	return rig
}

func (r *ringOutRig) seedHome(t *testing.T, home models.HomeNumber) {
	t.Helper()
	r.homes.mu.Lock()
	r.homes.homes[home] = models.Home{Number: home}
	r.homes.mu.Unlock()
}

// lastTimer returns the most recently armed ring timer.
func (r *ringOutRig) lastTimer(t *testing.T) *manualRingTimer {
	t.Helper()
	r.tmu.Lock()
	defer r.tmu.Unlock()
	if len(r.timers) == 0 {
		t.Fatalf("no ring timer was armed")
	}
	return r.timers[len(r.timers)-1]
}

// TestRingTimeoutRoutesToMachine covers Requirement 14.1: a dial that rings out
// (the ring timer fires with no present member having answered) routes the call
// to the machine and returns the callee's line to Idle. The caller end stays
// Dialing while it leaves a message.
func TestRingTimeoutRoutesToMachine(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	rig := newRingOutRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: "m-1", Home: callee, Name: "Al"}},
	})
	rig.seedHome(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if got := rig.lines.stateOf(callee); got != models.StateRinging {
		t.Fatalf("callee line = %s, want Ringing before timeout", got)
	}

	// Fire the ring timer: no one answered.
	if !rig.lastTimer(t).fire() {
		t.Fatalf("ring timer did not fire")
	}

	// 14.1 / PR-F6: a voicemail token was minted for the callee home, bound to
	// the caller home and the dialing member.
	if n := rig.machine.startedCount(); n != 1 {
		t.Fatalf("StartVoicemail called %d times, want 1", n)
	}
	want := voicemailStart{callee: callee, callerHome: caller, callerMember: "m-caller"}
	if got := rig.machine.started[0]; got != want {
		t.Fatalf("StartVoicemail = %+v, want %+v", got, want)
	}
	// MACHINE_ANSWERED went to the dialing member in the caller home, once,
	// carrying the offer.
	answers := rig.bcast.machineAnswers()
	if len(answers) != 1 {
		t.Fatalf("MACHINE_ANSWERED deliveries = %d, want 1", len(answers))
	}
	got := answers[0]
	if got.callerHome != caller || got.callerMember != "m-caller" {
		t.Fatalf("MACHINE_ANSWERED to (home %d, member %q), want (%d, m-caller)", got.callerHome, got.callerMember, caller)
	}
	if got.offer.Token != "vm-token-1" || got.offer.CalleeHome != callee || got.offer.MaxSeconds != models.MaxMessageSeconds || !got.offer.HasGreeting {
		t.Fatalf("MACHINE_ANSWERED offer = %+v", got.offer)
	}
	// The callee's unused room is released at ring-out.
	if n := rig.rooms.closedFor(callee); n != 1 {
		t.Fatalf("CloseRoom(callee) = %d at ring-out, want 1", n)
	}
	// The callee line returned to Idle; the caller stays Dialing (leaving a
	// message).
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("callee line = %s after ring-out, want Idle", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateDialing {
		t.Fatalf("caller line = %s after ring-out, want Dialing", got)
	}
	// The bell was silenced on the callee's browsers.
	if n := rig.bcast.stopRingsFor(callee); n < 1 {
		t.Fatalf("STOP_RING for callee = %d, want >= 1", n)
	}
}

// TestRingTimeoutThenCallerHangupReturnsIdle covers the call side of PR-F6:
// after a ring-out, the caller hanging up only returns its line to Idle and
// clears the machine bookkeeping (the message is written by the browser's
// upload, not by the hangup).
func TestRingTimeoutThenCallerHangupReturnsIdle(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)

	rig := newRingOutRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: "m-1", Home: callee, Name: "Al"}},
	})
	rig.seedHome(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	rig.lastTimer(t).fire() // ring out

	// The caller (still Dialing) hangs up after leaving a message.
	view, err := rig.svc.Hangup(ctx, caller, "m-caller")
	if err != nil {
		t.Fatalf("Hangup: %v", err)
	}

	// The voicemail bookkeeping is cleared and no second voicemail started.
	rig.svc.mu.Lock()
	_, active := rig.svc.machineActive[caller]
	_, dialing := rig.svc.dialingMembers[caller]
	rig.svc.mu.Unlock()
	if active || dialing {
		t.Fatalf("after hangup machineActive=%v dialingMember=%v, want both cleared", active, dialing)
	}
	if n := rig.machine.startedCount(); n != 1 {
		t.Fatalf("StartVoicemail called %d times, want 1", n)
	}
	// The caller's line is back to Idle.
	if view.State != models.StateIdle {
		t.Fatalf("returned view state = %s, want Idle", view.State)
	}
	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s after hangup, want Idle", got)
	}
}

// TestPickupBeforeTimeoutCancelsRingOut asserts that a present member answering
// before the timer fires cancels the ring-out: the cancelled timer never fires,
// and even a late fire routes nothing to the machine.
func TestPickupBeforeTimeoutCancelsRingOut(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const answerer = models.MemberID("m-callee")

	rig := newRingOutRig(t, map[models.HomeNumber][]models.Member{
		callee: {{ID: answerer, Home: callee, Name: "Al"}},
	})
	rig.seedHome(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, "m-caller", callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, answerer); err != nil {
		t.Fatalf("Pickup: %v", err)
	}

	// The ring timer was cancelled on pickup, so firing it is a no-op.
	if rig.lastTimer(t).fire() {
		t.Fatalf("ring timer fired after pickup cancelled it")
	}
	// Even if a stale fire slipped through, OnRingTimeout would see a non-
	// Ringing (Active) line and route nothing.
	if n := rig.machine.startedCount(); n != 0 {
		t.Fatalf("StartVoicemail called %d times after pickup, want 0", n)
	}
}

// TestOnRingTimeoutNeverEngagesOnNonRingingLine covers Requirement 14.6 and the
// machine-never-answers-busy invariant: OnRingTimeout routes to the machine
// ONLY from a Ringing line. For an Active, Idle, or Busy line it is a no-op — in
// particular a Busy line never engages the answering machine.
func TestOnRingTimeoutNeverEngagesOnNonRingingLine(t *testing.T) {
	const home = models.HomeNumber(10002)
	const peer = models.HomeNumber(10003)

	tests := []struct {
		name  string
		state models.LineState
	}{
		{name: "busy line never engages the machine", state: models.StateBusy},
		{name: "active line never engages the machine", state: models.StateActive},
		{name: "idle line never engages the machine", state: models.StateIdle},
		{name: "dialing line never engages the machine", state: models.StateDialing},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newRingOutRig(t, nil)
			p := peer
			// Seed the line directly into the given non-Ringing state.
			if err := rig.lines.SaveLine(context.Background(), models.Line{
				Home:     home,
				State:    tt.state,
				PeerHome: &p,
			}); err != nil {
				t.Fatalf("seed line: %v", err)
			}

			if err := rig.svc.OnRingTimeout(context.Background(), home); err != nil {
				t.Fatalf("OnRingTimeout: %v", err)
			}

			// The machine never engaged, and the line state is unchanged.
			if n := rig.machine.startedCount(); n != 0 {
				t.Fatalf("StartVoicemail called %d times for a %s line, want 0", n, tt.state)
			}
			if got := rig.lines.stateOf(home); got != tt.state {
				t.Fatalf("line changed from %s to %s, want unchanged", tt.state, got)
			}
		})
	}
}

// TestDialBusyLineNeverEngagesMachine covers Requirements 14.6 and 11.3 on the
// DIAL path (the busy-line-never-greeting invariant): a dial that competes for a
// line a DIFFERENT call already owns is classified Busy (ErrLineBusy + a Busy
// CallView) and NEVER reaches the answering machine — the MachineRouter's
// StartVoicemail is not invoked for the contested home, so the competing caller
// hears a busy signal, never the greeting/beep.
//
// This is distinct from TestOnRingTimeoutNeverEngagesOnNonRingingLine (which
// proves a Busy line is never routed on ring TIMEOUT): here the machine is
// wired via a recording fake and the assertion is made at the moment of the
// competing dial, so a Busy caller provably never enters the capture path. The
// contested line is driven to each state in which it is already owned (Ringing
// mid-setup and Active mid-call) via a table so the guard holds throughout the
// call's life.
func TestDialBusyLineNeverEngagesMachine(t *testing.T) {
	const a = models.HomeNumber(10001) // first caller (owns B's line)
	const b = models.HomeNumber(10002) // contested callee
	const c = models.HomeNumber(10003) // competing caller -> Busy
	const aMember = models.MemberID("m-a")
	const bMember = models.MemberID("m-b")
	const cMember = models.MemberID("m-c")

	tests := []struct {
		name string
		// answer, when true, has B pick up so the contested line is Active;
		// otherwise it is left Ringing mid-setup. Either way B's one line is
		// already owned by the A<->B call, so C's competing dial is Busy.
		answer bool
		// wantContested is B's expected line state after C's busy dial — the
		// existing call must be entirely undisturbed.
		wantContested models.LineState
	}{
		{
			name:          "competing dial to a Ringing line is Busy, machine never engaged",
			answer:        false,
			wantContested: models.StateRinging,
		},
		{
			name:          "competing dial to an Active line is Busy, machine never engaged",
			answer:        true,
			wantContested: models.StateActive,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			// newRingOutRig wires a recording fakeMachineRouter, so we can
			// assert StartVoicemail is never invoked by the busy dial.
			rig := newRingOutRig(t, map[models.HomeNumber][]models.Member{
				b: {{ID: bMember, Home: b, Name: "Bob"}},
			})
			rig.seedHome(t, a)
			rig.seedHome(t, b)
			rig.seedHome(t, c)
			ctx := context.Background()

			// A dials B so B's one line is owned by the A<->B call.
			if _, err := rig.svc.Dial(ctx, a, aMember, b); err != nil {
				t.Fatalf("A dials B: %v", err)
			}
			if tt.answer {
				if _, err := rig.svc.Pickup(ctx, b, bMember); err != nil {
					t.Fatalf("B picks up: %v", err)
				}
			}

			// C dials the contested line: it must be classified Busy.
			view, err := rig.svc.Dial(ctx, c, cMember, b)
			if !errors.Is(err, ErrLineBusy) {
				t.Fatalf("competing dial err = %v, want ErrLineBusy", err)
			}
			if view.State != models.StateBusy {
				t.Fatalf("competing dial view state = %s, want Busy", view.State)
			}

			// 14.6 + 11.3: the competing (busy) dial NEVER routed to the
			// machine — the busy caller gets the busy signal, never the
			// greeting. No voicemail was ever started.
			if n := rig.machine.startedCount(); n != 0 {
				t.Fatalf("StartVoicemail called %d times on a busy dial, want 0 (busy caller never hears the greeting)", n)
			}

			// The existing A<->B call is undisturbed and C is parked Busy.
			if got := rig.lines.stateOf(b); got != tt.wantContested {
				t.Fatalf("contested line B = %s, want %s (undisturbed)", got, tt.wantContested)
			}
			if got := rig.lines.stateOf(c); got != models.StateBusy {
				t.Fatalf("competing caller C = %s, want Busy", got)
			}

			// A busy caller hanging up returns Busy -> Idle and still never
			// touches the machine (it was never in the capture path).
			if _, err := rig.svc.Hangup(ctx, c, cMember); err != nil {
				t.Fatalf("busy caller Hangup: %v", err)
			}
			if got := rig.lines.stateOf(c); got != models.StateIdle {
				t.Fatalf("busy caller C = %s after hangup, want Idle", got)
			}
			if n := rig.machine.startedCount(); n != 0 {
				t.Fatalf("StartVoicemail called %d times after busy-caller hangup, want 0", n)
			}
		})
	}
}

// --- PR-D3 / D-PR-D3: Who's_On_The_Line home scoping + dialing-member --------
//
// These tests pin the two PR-D3 behaviors: (1) during a connected 2-home call
// each home's Who's_On_The_Line roster lists ONLY that home's own members —
// never the peer home's (the cross-home leak), and (2) a member who dials out
// appears on their OWN home's roster from the moment they dial (Line=Dialing),
// and is removed again if the dial is abandoned or hits a busy line.

// onTheLineSetFor reads the service's live on-the-line member-id set for a home
// directly (via the concrete *callService), so a test can assert the
// authoritative participant bookkeeping, not just what was broadcast.
func onTheLineSetFor(t *testing.T, svc CallService, home models.HomeNumber) map[models.MemberID]bool {
	t.Helper()
	cs, ok := svc.(*callService)
	if !ok {
		t.Fatalf("service is not *callService (%T); cannot read on-the-line set", svc)
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	out := map[models.MemberID]bool{}
	for id := range cs.onTheLine[home] {
		out[id] = true
	}
	return out
}

// TestOnTheLineScopedPerHomeDuringConnectedCall covers PR-D3 / D-PR-D3: in a
// connected 2-home call (A dials B, B answers, both Active) the broadcaster must
// receive Home A's OWN members for Home A and Home B's OWN members for Home B —
// NEVER one home's roster delivered to the other. This is the direct regression
// for the cross-home leak where Home A saw Home B's participants.
func TestOnTheLineScopedPerHomeDuringConnectedCall(t *testing.T) {
	const a = models.HomeNumber(10001)
	const b = models.HomeNumber(10002)
	const aMember = models.MemberID("m-a")
	const bMember = models.MemberID("m-b")

	// Both homes have present members so onTheLineMembers resolves real,
	// distinguishable rosters per home (names make a cross-leak obvious).
	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		a: {{ID: aMember, Home: a, Name: "Ann"}},
		b: {{ID: bMember, Home: b, Name: "Bob"}},
	})
	rig.seedHomeNumber(t, a)
	rig.seedHomeNumber(t, b)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, a, aMember, b); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, b, bMember); err != nil {
		t.Fatalf("Pickup: %v", err)
	}

	// Home A's panel lists ONLY Home A's member (the dialing caller), never B's.
	aRoster, ok := rig.bcast.lastOnTheLine(a)
	if !ok {
		t.Fatalf("no ON_THE_LINE pushed to Home A")
	}
	if got := onLineIDs(aRoster); !equalIDSets(got, map[models.MemberID]bool{aMember: true}) {
		t.Fatalf("Home A roster = %v, want only its own member %q (no cross-home leak)", got, aMember)
	}
	if onLineHas(aRoster, bMember) {
		t.Fatalf("Home A roster leaked Home B's member %q: %v", bMember, aRoster)
	}

	// Home B's panel lists ONLY Home B's member (the answerer), never A's.
	bRoster, ok := rig.bcast.lastOnTheLine(b)
	if !ok {
		t.Fatalf("no ON_THE_LINE pushed to Home B")
	}
	if got := onLineIDs(bRoster); !equalIDSets(got, map[models.MemberID]bool{bMember: true}) {
		t.Fatalf("Home B roster = %v, want only its own member %q (no cross-home leak)", got, bMember)
	}
	if onLineHas(bRoster, aMember) {
		t.Fatalf("Home B roster leaked Home A's member %q: %v", aMember, bRoster)
	}

	// The authoritative live sets are symmetric and home-scoped.
	if got := onTheLineSetFor(t, rig.svc, a); !equalIDSets(got, map[models.MemberID]bool{aMember: true}) {
		t.Fatalf("onTheLine[A] = %v, want {%s}", got, aMember)
	}
	if got := onTheLineSetFor(t, rig.svc, b); !equalIDSets(got, map[models.MemberID]bool{bMember: true}) {
		t.Fatalf("onTheLine[B] = %v, want {%s}", got, bMember)
	}
}

// TestDialingMemberOnOwnRosterImmediately covers PR-D3 / D-PR-D3: a member who
// dials out appears on their OWN home's Who's_On_The_Line from the moment they
// dial (before any pickup), with Line=Dialing. It also asserts the roster
// broadcast to the caller home included the dialing member.
func TestDialingMemberOnOwnRosterImmediately(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const dialingMember = models.MemberID("m-caller")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		caller: {{ID: dialingMember, Home: caller, Name: "Cora"}},
		callee: {{ID: "m-callee", Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, dialingMember, callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}

	// The caller home's line is Dialing and the dialing member is on its own
	// live on-the-line set immediately (before any pickup).
	if got := rig.lines.stateOf(caller); got != models.StateDialing {
		t.Fatalf("caller line = %s, want Dialing", got)
	}
	if got := onTheLineSetFor(t, rig.svc, caller); !equalIDSets(got, map[models.MemberID]bool{dialingMember: true}) {
		t.Fatalf("onTheLine[caller] after dial = %v, want {%s}", got, dialingMember)
	}

	// The roster broadcast to the caller home included the dialing member.
	callerRoster, ok := rig.bcast.lastOnTheLine(caller)
	if !ok {
		t.Fatalf("no ON_THE_LINE pushed to caller home on dial")
	}
	if !onLineHas(callerRoster, dialingMember) {
		t.Fatalf("caller roster on dial = %v, want to contain dialing member %q", callerRoster, dialingMember)
	}

	// The callee has not answered, so the callee's own roster is still empty —
	// the dialing member never appears on the callee's panel.
	if got := onTheLineSetFor(t, rig.svc, callee); len(got) != 0 {
		t.Fatalf("onTheLine[callee] before pickup = %v, want empty", got)
	}
}

// TestDialingMemberRemovedOnAbandon covers PR-D3 / D-PR-D3: after a member
// dials and then hangs up DURING RING (abandons before the callee answers),
// the caller is gone from their own home's on-the-line set and the latest
// roster broadcast to the caller home reflects the removal (empty).
func TestDialingMemberRemovedOnAbandon(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const dialingMember = models.MemberID("m-caller")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		caller: {{ID: dialingMember, Home: caller, Name: "Cora"}},
		callee: {{ID: "m-callee", Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, dialingMember, callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	// Sanity: the dialing member is on the roster before the abandon.
	if got := onTheLineSetFor(t, rig.svc, caller); !equalIDSets(got, map[models.MemberID]bool{dialingMember: true}) {
		t.Fatalf("onTheLine[caller] after dial = %v, want {%s}", got, dialingMember)
	}

	// The caller abandons the dial before anyone answers (Dialing -> Idle).
	if _, err := rig.svc.Hangup(ctx, caller, dialingMember); err != nil {
		t.Fatalf("Hangup during ring: %v", err)
	}

	// The caller is no longer stranded on their own roster.
	if got := onTheLineSetFor(t, rig.svc, caller); len(got) != 0 {
		t.Fatalf("onTheLine[caller] after abandon = %v, want empty (not stranded)", got)
	}
	// The latest roster broadcast to the caller home reflects the removal.
	callerRoster, ok := rig.bcast.lastOnTheLine(caller)
	if !ok {
		t.Fatalf("no ON_THE_LINE ever pushed to caller home")
	}
	if len(callerRoster) != 0 {
		t.Fatalf("latest caller roster after abandon = %v, want empty", callerRoster)
	}
}

// TestBusyDialDoesNotStrandCallerOnRoster covers PR-D3 / D-PR-D3: a dial to a
// BUSY callee must not leave the caller on their own home's Who's_On_The_Line.
// The dial-time roster add happens only on the successful (non-busy) path, so a
// busy dial never puts the caller on the roster in the first place.
func TestBusyDialDoesNotStrandCallerOnRoster(t *testing.T) {
	const a = models.HomeNumber(10001) // first caller, owns B's line
	const b = models.HomeNumber(10002) // callee whose line becomes busy
	const c = models.HomeNumber(10003) // competing caller, gets busy
	const aMember = models.MemberID("m-a")
	const bMember = models.MemberID("m-b")
	const cMember = models.MemberID("m-c")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		a: {{ID: aMember, Home: a, Name: "Ann"}},
		b: {{ID: bMember, Home: b, Name: "Bob"}},
		c: {{ID: cMember, Home: c, Name: "Cara"}},
	})
	rig.seedHomeNumber(t, a)
	rig.seedHomeNumber(t, b)
	rig.seedHomeNumber(t, c)
	ctx := context.Background()

	// A dials B so B's one line is owned by the A<->B call.
	if _, err := rig.svc.Dial(ctx, a, aMember, b); err != nil {
		t.Fatalf("A dials B: %v", err)
	}

	// C dials the contested line and is parked Busy.
	view, err := rig.svc.Dial(ctx, c, cMember, b)
	if !errors.Is(err, ErrLineBusy) {
		t.Fatalf("competing dial err = %v, want ErrLineBusy", err)
	}
	if view.State != models.StateBusy {
		t.Fatalf("competing dial view state = %s, want Busy", view.State)
	}

	// The busy caller C is NOT on its own home's on-the-line set.
	if got := onTheLineSetFor(t, rig.svc, c); len(got) != 0 {
		t.Fatalf("onTheLine[C] after busy dial = %v, want empty (busy caller never on roster)", got)
	}
}
