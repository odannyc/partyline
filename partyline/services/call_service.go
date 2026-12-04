package services

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// defaultRingTimeout is how long a line rings with no present member answering
// before the CallService routes the call to the answering machine (Req 14.1).
// The composition root overrides it from config (PARTYLINE_RING_TIMEOUT).
const defaultRingTimeout = 20 * time.Second

// Call signaling failure modes. These are sentinel errors so the server layer
// can translate them without matching on strings. The richer edge-case set
// (self-dial, number-not-in-service tones, etc.) lands in step 7; this skeleton
// surfaces only what the signaling transitions it implements can hit.
var (
	// ErrLineBusy is returned when a dial targets a home whose line is already
	// owned by a DIFFERENT call. The caller is parked in Busy (full busy-tone
	// UI + the undisturbed existing call come in step 7).
	ErrLineBusy = errors.New("partyline/services: the line is busy")
	// ErrLineInUse is returned when a member tries to place a NEW outbound dial
	// while their OWN home's line is already non-Idle (another housemate is
	// Dialing/Ringing/Active/Busy). The line is shared per home and driven by
	// one member at a time (PR-D1 / D-PR-D1): a competing outbound dial is
	// refused with all state left untouched. This is distinct from ErrLineBusy,
	// which is about the CALLEE's line being owned by another call — here it is
	// the CALLER's OWN line that is in use. A housemate may still ANSWER/JOIN a
	// ringing or active call via Pickup (the party-line path, Req 11.5); this
	// guard only blocks starting a new OUTBOUND dial.
	ErrLineInUse = errors.New("partyline/services: your line is already in use")
	// ErrNotRinging is returned when a pickup arrives for a line that is
	// neither Ringing nor Active — there is nothing to answer.
	ErrNotRinging = errors.New("partyline/services: line is not ringing")
	// ErrNotActive is returned when a hangup arrives for a line that is not in
	// a state a member can hang up from (Idle/Busy — there is no call to end).
	ErrNotActive = errors.New("partyline/services: line is not on a call")
	// ErrSelfDial is returned when a member dials their own home number. The
	// dial is rejected and the line is left Idle (Req 12.1) — a home can never
	// ring itself.
	ErrSelfDial = errors.New("partyline/services: cannot dial your own home")
	// ErrRoomUnavailable is returned when the LiveKit room or a participant
	// token cannot be provisioned for a call. It is a NON-FATAL error: the call
	// service reverts the affected line(s) to Idle before returning it, so the
	// demo stays stable and the user can retry. The server layer translates it
	// to a gentle "audio unavailable, try again" cue rather than a crash.
	ErrRoomUnavailable = errors.New("partyline/services: call audio is temporarily unavailable")
)

// errRoomUnavailable wraps a low-level LiveKit failure as ErrRoomUnavailable so
// callers can match the sentinel with errors.Is while the underlying cause
// stays attached for logging.
func errRoomUnavailable(cause error) error {
	return fmt.Errorf("%w: %v", ErrRoomUnavailable, cause)
}

// callerParticipantPrefix tags the FALLBACK LiveKit participant identity for
// the REMOTE CALLER of a call. Normally the caller is admitted under the
// dialing member's id, remembered at Dial time (PR-E5 / D-PR-E5), exactly like
// an answering/joining member. Only when no dialing member is recorded
// (defensive) is the caller admitted under the synthetic per-home identity
// "caller-<callerHome>". The prefix lets the broadcaster recognize that
// fallback admission: no connection registers under the synthetic id, so its
// JOIN_ROOM is fanned to the caller home's live connection(s) instead of
// matched by member id.
const callerParticipantPrefix = "caller-"

// CallerParticipantIdentity builds the synthetic (fallback) LiveKit participant
// identity for the remote caller of a call originating from callerHome, used
// only when the dialing member is unknown. It is exported so the server layer
// (the CallBroadcaster) can recognize such an admission and fan its JOIN_ROOM
// to the caller home's connections.
func CallerParticipantIdentity(callerHome models.HomeNumber) string {
	return callerParticipantPrefix + strconv.Itoa(int(callerHome))
}

// IsCallerParticipantIdentity reports whether a participant identity names a
// remote caller (built by CallerParticipantIdentity) rather than a member id.
// The CallBroadcaster uses it to decide whether to fan a JOIN_ROOM to the whole
// caller home (a caller admission) or deliver it point-to-point to the one
// connection whose member id matches (an answerer / party-line joiner).
func IsCallerParticipantIdentity(identity string) bool {
	return strings.HasPrefix(identity, callerParticipantPrefix)
}

// isBusy reports whether a home's line is already owned by a call, so a
// competing dial to that home must be classified Busy. This is the single-line
// invariant from Req 11.1/11.2: a home has exactly one line and at most one
// distinct call may own it at a time.
//
// A line is free to ring only from Idle; every other state means a call already
// holds it — Ringing/Dialing (a call is being set up on the line) or Active (a
// conversation, possibly a party line, is in progress), and Busy itself (a
// prior competing dial is still parked). So isBusy is true for any non-Idle
// line. A housemate joining their own Active line does so through Pickup (the
// party-line path, Req 11.5), not Dial, so this check never blocks a legitimate
// party-line join.
func isBusy(line models.Line) bool {
	return line.State != models.StateIdle
}

// callService is the default CallService implementation. The LiveKit adapter is
// injected as an interface (defined here to keep services free of any LiveKit
// SDK import); the concrete adapter is constructed in cmd/server/main.go.
//
// This is the ring-signaling skeleton (task 4.3): it drives the Idle -> Dialing
// / Ringing -> Active -> Idle edges, fans out RING to every present member of a
// dialed home, and keeps the "who's on the line" set. LiveKit is stubbed (the
// RoomController calls are made but real audio lands in step 5), and the full
// party-line join/drop (step 6) and busy/edge-case logic (step 7) are
// deliberately out of scope here — the skeleton stays minimal but correct for
// the transitions this task owns.
type callService struct {
	lines    store.LineStore
	homes    store.HomeStore
	livekit  RoomController
	presence PresenceLookup
	bcast    CallBroadcaster
	machine  MachineRouter

	ringTimeout time.Duration
	// newTimer builds the ring timer. It is a field so tests can substitute a
	// manually fired timer and drive the ring-out path deterministically
	// without waiting real wall-clock time. Production uses time.AfterFunc.
	newTimer func(d time.Duration, fn func()) ringTimer

	// mu guards the OnTheLine participant sets, the per-home ring timers, and
	// the answering-machine bookkeeping. The line's state is the durable source
	// of truth in the store; these are live, per-process signaling state.
	mu        sync.Mutex
	onTheLine map[models.HomeNumber]map[models.MemberID]struct{}
	// dialingMembers remembers which member of a caller home lifted the
	// receiver to place an outbound call, keyed by caller home. The dialing
	// member is not carried on the durable Line row (which tracks only
	// Home/State/PeerHome/RoomName), so it is held here from the moment Dial
	// moves the caller to Dialing until the call connects. When the callee
	// answers (markPeerActive), the remembered member is added to the CALLER
	// home's on-the-line set so BOTH homes have a symmetric participant set —
	// that symmetry is what lets a caller hangup drive the last-participant-out
	// teardown correctly (PR-C1 / D-PR-C1). The entry is cleared when the call
	// connects or the dial is abandoned/torn down.
	dialingMembers map[models.HomeNumber]models.MemberID
	// roomOwner maps a call's LiveKit room name to the home whose line OWNS
	// that room (the callee — the end the room was ensured for). Both ends of a
	// call carry the same RoomName on their line row, but the room is keyed by
	// a single home number for CloseRoom; this map lets a teardown from EITHER
	// end close the ACTUAL room (the callee's) rather than the hanging-up
	// home's — which, for a caller hangup, never owned a room (PR-C1 /
	// D-PR-C1). The entry is cleared when the room is closed.
	roomOwner map[string]models.HomeNumber
	// ringTimers holds the active ring timer per callee home so a pickup or a
	// caller hangup during ring can cancel the pending ring-out.
	ringTimers map[models.HomeNumber]ringTimer
	// machineActive records, for a caller home whose call rang out to the
	// answering machine, the callee home it is leaving a message for (PR-F6).
	// The caller stays Dialing while its browser records, so the shared-line
	// lockout and the UI stay consistent; the caller's hangup (or the liveness
	// sweep) clears the entry and returns the caller to Idle. It is keyed by
	// the CALLER because a home has one line: the callee is Idle again and may
	// take another call (and ring out again) while this message is recorded.
	machineActive map[models.HomeNumber]models.HomeNumber // caller -> callee

	// now is the clock the liveness sweep (PR-E7) compares line UpdatedAt
	// against; sweepGrace is how recently written a line may be and still be
	// skipped by the sweep; newSweepTicker builds the sweep loop's ticker.
	// Tests inject all three (see call_sweep.go).
	now            func() time.Time
	sweepGrace     time.Duration
	newSweepTicker func(d time.Duration) (<-chan time.Time, func())
}

// ringTimer is the minimal timer abstraction the call service needs: it can be
// stopped before it fires. time.Timer satisfies it; tests supply a fake whose
// firing they control.
type ringTimer interface {
	Stop() bool
}

// MachineRouter is the narrow port the call service needs to hand an unanswered
// ringing call to the answering machine. The MachineService satisfies it;
// declaring it here (consumer side) keeps the dependency pointing inward — the
// call layer rings out to the machine without importing its implementation, and
// never engages the machine for a Busy line (the only routing path is a timed
// out Ringing line, see OnRingTimeout). A nil router disables ring-out (the
// line simply returns to Idle on timeout), keeping the service constructable
// before the machine exists and unit-testable in isolation.
type MachineRouter interface {
	// StartVoicemail mints the single-use voicemail token for a caller whose
	// call to callee rang out (PR-F6). The call service delivers the returned
	// offer to the dialing member's browser, which records and uploads the
	// message itself.
	StartVoicemail(ctx context.Context, callee, callerHome models.HomeNumber, callerMember models.MemberID) (VoicemailOffer, error)
}

// RoomController is the narrow port the call service needs from the LiveKit
// adapter. Declaring it here (consumer side) keeps the dependency pointing
// inward: the infrastructure adapter implements an interface owned by the
// domain-facing service layer.
//
// EnsureRoom maps a home line to exactly one room and is idempotent. MintToken
// issues a scoped per-participant access token for that home's room and a given
// identity, so an answerer's and the remote caller's tokens are confined to the
// one line they joined. CloseRoom tears the room down when the last participant
// hangs up.
type RoomController interface {
	EnsureRoom(ctx context.Context, home models.HomeNumber) (string, error)
	MintToken(ctx context.Context, home models.HomeNumber, identity string) (string, error)
	CloseRoom(ctx context.Context, home models.HomeNumber) error
}

// PresenceLookup is the narrow port the call service needs to ring a dialed
// home: the set of members currently present there. The PresenceService
// satisfies it, so the call layer rings exactly the live members without
// importing the hub or the session store directly.
type PresenceLookup interface {
	WhosHome(ctx context.Context, home models.HomeNumber) ([]models.Member, error)
}

// CallBroadcaster is the narrow port the call service needs to push ring and
// call-state events to the browsers of a home's members. The WebSocket hub (in
// the server package) implements it; declaring it here (consumer side) keeps
// the dependency pointing inward. All delivery is scoped per home so signaling
// never leaks across homes.
type CallBroadcaster interface {
	// BroadcastRing rings every present member of home (the mechanical bell
	// fires in each browser). fromHome identifies the caller's home and
	// fromName is its display name for caller ID ("" when unnamed, PR-G7).
	BroadcastRing(home models.HomeNumber, fromHome models.HomeNumber, fromName string)
	// StopRing tells home's browsers to silence the mechanical bell (the call
	// was answered or the caller hung up during ring).
	StopRing(home models.HomeNumber)
	// BroadcastCallState pushes a home's current line state to its members so
	// their UI reflects the transition.
	BroadcastCallState(home models.HomeNumber, state models.LineState)
	// BroadcastOnTheLine pushes the current "who's on the line" roster to a
	// home's members.
	BroadcastOnTheLine(home models.HomeNumber, members []models.Member)
	// Admit delivers a JOIN_ROOM to a single participant's browser so it joins
	// the LiveKit room and publishes its mic. identity names the participant
	// (the answering member id, or a caller ref); home is the participant's own
	// home (where its connection lives), which may differ from the room's home
	// since the remote caller is admitted to the callee's room from its own
	// home's connection. room is the LiveKit room name and token is the scoped
	// per-participant access token.
	Admit(home models.HomeNumber, identity string, room string, token string)
	// MachineAnswered tells the dialing member's browser that the callee's
	// answering machine picked up (PR-F6), carrying the voicemail offer (token,
	// callee home, max length, whether a greeting exists). Like a caller
	// Admit it is delivered point-to-point to callerMember's connection in
	// callerHome; with no known member ("") it goes to every connection of
	// callerHome.
	MachineAnswered(callerHome models.HomeNumber, callerMember models.MemberID, offer VoicemailOffer)
}

// noopCallBroadcaster is a safe default used when no broadcaster is wired (e.g.
// isolated unit tests): every fan-out is a no-op so the signaling logic stays
// testable without the hub.
type noopCallBroadcaster struct{}

func (noopCallBroadcaster) BroadcastRing(models.HomeNumber, models.HomeNumber, string) {}
func (noopCallBroadcaster) StopRing(models.HomeNumber)                                 {}
func (noopCallBroadcaster) BroadcastCallState(models.HomeNumber, models.LineState)     {}
func (noopCallBroadcaster) BroadcastOnTheLine(models.HomeNumber, []models.Member)      {}
func (noopCallBroadcaster) Admit(models.HomeNumber, string, string, string)            {}
func (noopCallBroadcaster) MachineAnswered(models.HomeNumber, models.MemberID, VoicemailOffer) {
}

// CallOption customizes a callService at construction.
type CallOption func(*callService)

// WithCallBroadcaster injects the broadcaster used to fan out RING / CALL_STATE
// / ON_THE_LINE. It is set from the composition root once the hub exists; a nil
// broadcaster falls back to the no-op so the service can be unit-tested in
// isolation.
func WithCallBroadcaster(b CallBroadcaster) CallOption {
	return func(s *callService) {
		if b != nil {
			s.bcast = b
		}
	}
}

// WithPresenceLookup injects the present-members lookup used to ring a dialed
// home. The PresenceService satisfies PresenceLookup; the composition root
// wires it in. Without it, a dialed home rings no one (the line still goes to
// Ringing), which keeps the service constructable before presence exists.
func WithPresenceLookup(p PresenceLookup) CallOption {
	return func(s *callService) { s.presence = p }
}

// WithMachineRouter injects the answering-machine router used to ring out an
// unanswered call to the machine on timeout. The MachineService satisfies it;
// the composition root wires it in. Without it, a ring timeout simply returns
// the line to Idle (no machine), keeping the service constructable before the
// machine exists.
func WithMachineRouter(m MachineRouter) CallOption {
	return func(s *callService) {
		if m != nil {
			s.machine = m
		}
	}
}

// WithRingTimeout sets how long a line rings before routing to the answering
// machine. The composition root supplies the configured value; a non-positive
// duration is ignored so the default stands.
func WithRingTimeout(d time.Duration) CallOption {
	return func(s *callService) {
		if d > 0 {
			s.ringTimeout = d
		}
	}
}

// withRingTimer injects the ring-timer factory for deterministic tests
// (unexported: only tests in this package use it). A test supplies a timer it
// fires by hand so the ring-out path runs without real wall-clock delay.
func withRingTimer(factory func(d time.Duration, fn func()) ringTimer) CallOption {
	return func(s *callService) {
		if factory != nil {
			s.newTimer = factory
		}
	}
}

// NewCallService constructs a CallService over the injected store, home
// registry, LiveKit room controller, and options (presence lookup +
// broadcaster). The broadcaster/presence are optional so the service is
// unit-testable in isolation; the composition root supplies the real ones.
func NewCallService(lines store.LineStore, homes store.HomeStore, livekit RoomController, opts ...CallOption) CallService {
	return newCallService(lines, homes, livekit, opts...)
}

// newCallService is the concrete constructor returning the unexported type so
// the composition root / tests can reach it without a type assertion.
func newCallService(lines store.LineStore, homes store.HomeStore, livekit RoomController, opts ...CallOption) *callService {
	s := &callService{
		lines:          lines,
		homes:          homes,
		livekit:        livekit,
		bcast:          noopCallBroadcaster{},
		ringTimeout:    defaultRingTimeout,
		onTheLine:      make(map[models.HomeNumber]map[models.MemberID]struct{}),
		dialingMembers: make(map[models.HomeNumber]models.MemberID),
		roomOwner:      make(map[string]models.HomeNumber),
		ringTimers:     make(map[models.HomeNumber]ringTimer),
		machineActive:  make(map[models.HomeNumber]models.HomeNumber),
		now:            time.Now,
		sweepGrace:     DefaultCallSweepInterval,
		newSweepTicker: realSweepTicker,
	}
	// Default ring timer: time.AfterFunc runs fn in its own goroutine after d.
	s.newTimer = func(d time.Duration, fn func()) ringTimer {
		return time.AfterFunc(d, fn)
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// SetCallBroadcaster late-binds the broadcaster. Like presence, the hub that
// implements it is constructed alongside the service at the composition root,
// so the service can be built first and wired after the hub exists.
func (s *callService) SetCallBroadcaster(b CallBroadcaster) {
	if b != nil {
		s.bcast = b
	}
}

// SetMachineRouter late-binds the answering-machine router. The machine service
// is constructed alongside the call service at the composition root; this lets
// the call service be built first and wired to the machine afterward.
func (s *callService) SetMachineRouter(m MachineRouter) {
	if m != nil {
		s.machine = m
	}
}

// startRingTimer arms the ring timer for a newly ringing callee home: when it
// fires, OnRingTimeout routes the call to the answering machine if still
// unanswered. Any existing timer for the home is stopped first so a re-ring
// never leaves two timers racing. A zero/negative timeout or a missing timer
// factory disables ring-out.
func (s *callService) startRingTimer(home models.HomeNumber) {
	if s.newTimer == nil || s.ringTimeout <= 0 {
		return
	}
	s.mu.Lock()
	if existing, ok := s.ringTimers[home]; ok {
		existing.Stop()
	}
	// The timer callback runs on its own goroutine (time.AfterFunc) with a
	// fresh background context: it is not tied to the dialer's request.
	t := s.newTimer(s.ringTimeout, func() {
		_ = s.OnRingTimeout(context.Background(), home)
	})
	s.ringTimers[home] = t
	s.mu.Unlock()
}

// cancelRingTimer stops and clears the pending ring timer for a callee home, if
// any. It is called when the ring is resolved before timeout — a present member
// answers (Pickup) or the caller abandons the ring (Hangup during ring) — so a
// resolved ring never later routes to the machine.
func (s *callService) cancelRingTimer(home models.HomeNumber) {
	s.mu.Lock()
	if t, ok := s.ringTimers[home]; ok {
		t.Stop()
		delete(s.ringTimers, home)
	}
	s.mu.Unlock()
}

// getLine reads a home's line, treating a never-written line as Idle: a home
// that has never placed or received a call has a free line, so the absence of a
// row is not an error.
func (s *callService) getLine(ctx context.Context, home models.HomeNumber) (models.Line, error) {
	line, err := s.lines.GetLine(ctx, home)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return models.Line{Home: home, State: models.StateIdle}, nil
		}
		return models.Line{}, err
	}
	if line.State == "" {
		line.State = models.StateIdle
	}
	return line, nil
}

// transition writes a line's next state (validated against the machine), peer,
// and room, then broadcasts CALL_STATE to the home. It is the single write path
// so every state change is legal and observable. An illegal edge is a
// programming error in the caller and is returned as an error rather than
// silently applied.
func (s *callService) transition(ctx context.Context, line models.Line, next models.LineState, peer *models.HomeNumber, room string) (models.Line, error) {
	if !line.State.CanTransition(next) {
		return models.Line{}, errInvalidTransition(line.State, next)
	}
	line.State = next
	line.PeerHome = peer
	line.RoomName = room
	if err := s.lines.SaveLine(ctx, line); err != nil {
		return models.Line{}, err
	}
	s.bcast.BroadcastCallState(line.Home, next)
	return line, nil
}

// Dial transitions the caller's home to Dialing and the callee's home to
// Ringing, ensures the LiveKit room for the callee (stubbed), and fans out RING
// to every present member of the callee home. A callee whose line is owned by a
// DIFFERENT call parks the caller in Busy (ErrLineBusy). A self-dial is
// rejected with ErrSelfDial and an unknown number with ErrNumberNotInService;
// both leave the caller's line Idle with no partial state (Req 12.1, 12.2).
func (s *callService) Dial(ctx context.Context, from models.HomeNumber, member models.MemberID, to models.HomeNumber) (CallView, error) {
	// Self-dial is rejected before any state is touched: a home can never ring
	// itself, and the dialing line stays Idle (Req 12.1). Checked ahead of the
	// home lookup and any room/line write so no partial state is produced.
	if from == to {
		return CallView{}, ErrSelfDial
	}

	// Shared-line lockout (PR-D1 / D-PR-D1), belt-and-suspenders for the UI
	// lock: the home's line is a shared resource driven by one member at a time.
	// If the CALLER's OWN line is already non-Idle (a housemate is Dialing/
	// Ringing/Active/Busy), refuse this competing outbound dial with all state
	// left untouched — no transition, no room, no ring. This enforces the
	// shared-line invariant even if the UI lock is bypassed. It is distinct from
	// the callee-busy path below (which is about the CALLEE's line); here it is
	// the caller's own line that is in use. A housemate ANSWERING/JOINING a
	// ringing/active call uses Pickup, not Dial, so this never blocks a
	// legitimate party-line join (Req 11.5). Checked before the home lookup so a
	// rejected dial produces no partial state.
	fromLine, err := s.getLine(ctx, from)
	if err != nil {
		return CallView{}, err
	}
	if fromLine.State != models.StateIdle {
		return CallView{}, ErrLineInUse
	}

	// Confirm the target home exists; an unknown number is not in service
	// (Req 12.2). The lookup happens before any line/room write, so an unknown
	// number leaves the caller's line Idle with no partial state.
	if _, err := s.homes.GetHome(ctx, to); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return CallView{}, ErrNumberNotInService
		}
		return CallView{}, err
	}

	calleeLine, err := s.getLine(ctx, to)
	if err != nil {
		return CallView{}, err
	}

	// Single-line rule (Req 11.1–11.4): the callee's one line can be owned by
	// at most one distinct call at a time. If a DIFFERENT call already owns the
	// line, this competing dial is classified Busy — the caller hears a busy
	// tone and sees busy UI (Req 11.3) while the existing call is left entirely
	// undisturbed (Req 11.4). A dial always originates from a different home
	// than the callee (self-dial was already rejected above), so a non-Idle
	// callee line is by definition owned by another call; a present housemate
	// joining their OWN Active line does so via Pickup (party line), never Dial,
	// and is therefore never routed through this busy path (Req 11.5).
	if isBusy(calleeLine) {
		// The state machine only permits Busy from Dialing (never directly from
		// Idle), so the caller is moved Idle -> Dialing -> Busy: they lifted the
		// receiver to dial, then got the busy signal. No room is reserved for a
		// busy caller — the busy end never joins the callee's line.
		dialing, derr := s.transition(ctx, fromLine, models.StateDialing, &to, "")
		if derr != nil {
			return CallView{}, derr
		}
		busy, berr := s.transition(ctx, dialing, models.StateBusy, &to, "")
		if berr != nil {
			return CallView{}, berr
		}
		return CallView{Home: busy.Home, State: busy.State}, ErrLineBusy
	}

	// Ensure the LiveKit room for the callee's line. The room name is carried
	// on both ends' line rows so a pickup can admit participants to it. A room
	// failure here must not wedge the line: both ends stay Idle and the error
	// is surfaced as non-fatal so the caller can retry.
	room, err := s.livekit.EnsureRoom(ctx, to)
	if err != nil {
		return CallView{}, errRoomUnavailable(err)
	}
	// Record which home OWNS this room (the callee it was ensured for) so a
	// later teardown from EITHER end closes the real room rather than the
	// hanging-up home's (PR-C1 / D-PR-C1).
	s.rememberRoomOwner(room, to)

	// Caller: Idle -> Dialing (peer = callee). The transition broadcasts
	// CALL_STATE=Dialing to the caller's whole house.
	if _, err := s.transition(ctx, fromLine, models.StateDialing, &to, room); err != nil {
		return CallView{}, err
	}
	// Remember the dialing member so that, when the callee answers, the caller
	// can be recorded on its OWN home's on-the-line set (symmetric participant
	// sets — PR-C1 / D-PR-C1). The dialing member is not carried on the durable
	// line row, so it is held here until the call connects or is abandoned.
	s.rememberDialingMember(from, member)
	// Also reflect the dialing member on the caller home's OWN on-the-line set
	// from the moment they dial, so dialing out is itself "being on the line"
	// (PR-D3 / D-PR-D3): the member appears on their own home's
	// Who's_On_The_Line immediately, with Line=Dialing. This add happens only
	// on the SUCCESSFUL dial path (after the busy check above), so a busy dial
	// never strands the caller on the roster. It is idempotent with the
	// connect-time add in markPeerActive (addParticipant uses a set).
	s.addParticipant(from, member)
	if err := s.broadcastOnTheLine(ctx, from); err != nil {
		return CallView{}, err
	}
	// Callee: Idle -> Ringing (peer = caller).
	calleeRinging, err := s.transition(ctx, calleeLine, models.StateRinging, &from, room)
	if err != nil {
		return CallView{}, err
	}

	// Fan out RING to every present member of the callee home so each browser
	// rings its mechanical bell, with the caller's home name as caller ID.
	s.bcast.BroadcastRing(to, from, s.homeName(ctx, from))

	// Arm the ring timer: if no present member answers before it fires, the
	// call rings out to the answering machine (Req 14.1).
	s.startRingTimer(to)

	return CallView{Home: calleeRinging.Home, State: calleeRinging.State}, nil
}

// homeName looks up a home's display name for caller ID (PR-G7). It is
// best-effort: caller ID is cosmetic, so a lookup failure must never block a
// ring, and the callee simply sees the number alone ("" name).
func (s *callService) homeName(ctx context.Context, home models.HomeNumber) string {
	h, err := s.homes.GetHome(ctx, home)
	if err != nil {
		return ""
	}
	return h.Name
}

// Pickup answers a ringing line (Ringing -> Active) or joins an already-Active
// line (party line). On a Ringing pickup it admits BOTH the answering member
// and the remote caller to the callee's one room with scoped per-participant
// tokens (step 5), records the answering member on the line, and moves both
// ends to Active. On an Active pickup the joining member is admitted to the
// same existing room (party line); full multi-party mixing lands in step 6. A
// room/token failure reverts the line to a safe state and surfaces a non-fatal
// ErrRoomUnavailable.
func (s *callService) Pickup(ctx context.Context, home models.HomeNumber, member models.MemberID) (CallView, error) {
	line, err := s.getLine(ctx, home)
	if err != nil {
		return CallView{}, err
	}

	switch line.State {
	case models.StateRinging:
		// Any present member may answer: Ringing -> Active. Admit BOTH the
		// answering member and the remote caller to the room with scoped
		// per-participant tokens BEFORE committing the transition, so a room /
		// token failure reverts the line to Idle rather than leaving a line
		// Active against a room nobody can join.
		caller := line.PeerHome
		// A present member answered before the ring timed out: cancel the
		// pending ring-out so the answering machine never engages (Req 14.1 is
		// a timeout-with-no-answer condition).
		s.cancelRingTimer(home)
		if err := s.admitPickup(ctx, home, member, caller, line.RoomName); err != nil {
			s.abortRinging(ctx, home, caller)
			return CallView{}, errRoomUnavailable(err)
		}

		active, err := s.transition(ctx, line, models.StateActive, caller, line.RoomName)
		if err != nil {
			return CallView{}, err
		}
		// Silence the bell on every callee browser now that the call is
		// answered.
		s.bcast.StopRing(home)
		s.addParticipant(home, member)
		// The caller side (peer) follows the callee to Active so both ends
		// agree the call is up.
		if active.PeerHome != nil {
			if err := s.markPeerActive(ctx, *active.PeerHome, home, active.RoomName); err != nil {
				return CallView{}, err
			}
		}
		// The participant set just changed (empty -> the answering member), so
		// push the fresh Who's_On_The_Line roster to BOTH ends of the call —
		// the callee house and the remote caller (Req 10.5). The caller thereby
		// sees every participant who is on the line, which, combined with all
		// participants sharing the one room, delivers every participant's audio
		// to the caller (Req 10.3).
		if err := s.broadcastOnTheLine(ctx, home); err != nil {
			return CallView{}, err
		}
		return s.viewOf(ctx, home)
	case models.StateActive:
		// Party-line join: admit the joining member to the existing room with
		// its own scoped token (full multi-party mixing lands in step 6; the
		// admission + room reuse is wired here). A room/token failure here does
		// not disturb the existing Active call — only this join fails — so the
		// error is surfaced non-fatally without changing the line state.
		if _, err := s.livekit.EnsureRoom(ctx, home); err != nil {
			return CallView{}, errRoomUnavailable(err)
		}
		token, err := s.livekit.MintToken(ctx, home, string(member))
		if err != nil {
			return CallView{}, errRoomUnavailable(err)
		}
		s.bcast.Admit(home, string(member), line.RoomName, token)
		s.addParticipant(home, member)
		// The participant set grew by one: push the updated roster to BOTH the
		// party-line house and the remote caller (Req 10.2, 10.5). The line
		// stays Active throughout — a housemate joining never leaves Active and
		// is never classified Busy.
		if err := s.broadcastOnTheLine(ctx, home); err != nil {
			return CallView{}, err
		}
		return s.viewOf(ctx, home)
	default:
		return CallView{}, ErrNotRinging
	}
}

// admitPickup admits both ends of a newly answered call to the callee's room
// with scoped per-participant tokens: the answering member (in the callee home)
// and the remote caller (in the peer home). It ensures the room first so the
// mapping "one room per home line" holds even if the dial-time EnsureRoom was a
// stub/no-op, then mints a distinct token per participant so neither token can
// reach another home's line. Any room/token failure is returned so the caller
// can revert the line and surface a non-fatal error.
func (s *callService) admitPickup(ctx context.Context, home models.HomeNumber, answerer models.MemberID, caller *models.HomeNumber, room string) error {
	if _, err := s.livekit.EnsureRoom(ctx, home); err != nil {
		return err
	}
	answererTok, err := s.livekit.MintToken(ctx, home, string(answerer))
	if err != nil {
		return err
	}
	s.bcast.Admit(home, string(answerer), room, answererTok)

	// Admit the remote caller to the SAME room (the callee's line). The
	// caller's JOIN_ROOM is delivered in its own home, but the token is scoped
	// to the callee's room (MintToken's home is the ROOM's home) so both ends
	// share one line.
	if caller != nil {
		callerIdentity := s.callerIdentity(*caller)
		callerTok, err := s.livekit.MintToken(ctx, home, callerIdentity)
		if err != nil {
			return err
		}
		s.bcast.Admit(*caller, callerIdentity, room, callerTok)
	}
	return nil
}

// callerIdentity picks the LiveKit participant identity for the remote caller
// of a call placed from callerHome (PR-E5 / D-PR-E5). When the dialing member
// is remembered (the normal case: Dial records it), the caller is admitted
// under that member id, so the identity is unique per member and the hub
// delivers the JOIN_ROOM point-to-point to that member's one connection. A
// second tab or browser in the caller home therefore never joins under the
// same identity and LiveKit never kicks one as a duplicate.
//
// The dialing member is PEEKED, not taken: markPeerActive (which runs after
// admitPickup in Pickup) still takes it to place the caller on its own home's
// on-the-line set.
//
// If no dialing member is recorded (defensive; not expected on the Pickup
// path), it falls back to the synthetic per-home CallerParticipantIdentity,
// which the hub fans to every connection of the caller home.
func (s *callService) callerIdentity(callerHome models.HomeNumber) string {
	if member, ok := s.peekDialingMember(callerHome); ok && member != "" {
		return string(member)
	}
	return CallerParticipantIdentity(callerHome)
}

// abortRinging is the graceful-failure path when admitting a pickup fails: it
// releases the (unused) room and returns both ends of the call to Idle so a
// LiveKit hiccup leaves the line in a safe state the user can retry from,
// rather than wedged in Ringing/Dialing. Teardown errors are swallowed (the
// room may never have been created); the goal is to leave the machine clean.
func (s *callService) abortRinging(ctx context.Context, home models.HomeNumber, caller *models.HomeNumber) {
	_ = s.livekit.CloseRoom(ctx, home)
	s.bcast.StopRing(home)

	if line, err := s.getLine(ctx, home); err == nil {
		s.forgetRoomOwner(line.RoomName)
		if line.State != models.StateIdle {
			_, _ = s.transition(ctx, line, models.StateIdle, nil, "")
		}
	}
	if caller != nil {
		// Drop the remembered dialing member so it cannot leak into a later
		// call, and remove the caller from its OWN home's on-the-line set
		// (populated at Dial time, PR-D3) so a reverted pickup does not strand
		// the dialing member on the roster. removeDialingCaller re-broadcasts
		// the caller home's own roster.
		s.forgetDialingMember(*caller)
		s.removeDialingCaller(ctx, *caller)
		_ = s.returnPeerToIdle(ctx, *caller)
	}
}

// Hangup ends a member's involvement with the line. Its behavior depends on the
// line's current state:
//
//   - Active: removes the member from the on-the-line set. When the set empties
//     the room is closed and the line (and its peer) return to Idle; a drop that
//     leaves others connected keeps the line Active and rebroadcasts the roster.
//   - Dialing: the caller abandoned the call before anyone answered. The caller
//     returns Dialing -> Idle, the ringing callee returns Ringing -> Idle, the
//     mechanical bell is silenced on every callee browser, and the unused room
//     is released (Req 12.3, 12.4).
//   - Ringing: the callee set the receiver back down without answering. This is
//     the symmetric cleanup of the Dialing case — the callee returns
//     Ringing -> Idle, the dialing caller returns Dialing -> Idle, the bell is
//     silenced, and the unused room is released.
//
// Idle/Busy lines have no call to hang up and are rejected with ErrNotActive.
// Every state write goes through transition (the single validated write path),
// so no illegal edge is introduced.
func (s *callService) Hangup(ctx context.Context, home models.HomeNumber, member models.MemberID) (CallView, error) {
	line, err := s.getLine(ctx, home)
	if err != nil {
		return CallView{}, err
	}

	switch line.State {
	case models.StateActive:
		// fall through to the party-line drop / last-participant-out path below.
	case models.StateDialing, models.StateRinging:
		// A caller who was routed to the answering machine is still Dialing
		// (the callee line returned to Idle at ring-out) while its browser
		// records a message. If this hangup ends such a voicemail, just return
		// the caller's own line to Idle; the browser uploads the recording
		// with its token separately. This is distinct from abandoning a
		// still-ringing call.
		if view, done, err := s.leaveMachineOnHangup(ctx, line); done || err != nil {
			return view, err
		}
		// The call was abandoned before it connected — from either end. Cancel
		// the pending ring and tear down the unused room for whichever line
		// holds the ringing callee, then return BOTH ends to Idle. The ringing
		// callee is the end whose room must be released: for a Dialing hangup
		// that is the peer, for a Ringing hangup it is this home.
		return s.hangupDuringRing(ctx, line)
	case models.StateBusy:
		// The caller who got a busy signal hangs up (Req 11.6): their line
		// returns Busy -> Idle so they can dial again. A busy caller never
		// owns the callee's room or the on-the-line set, so there is nothing to
		// tear down and the existing call on the callee's line stays undisturbed
		// (Req 11.4) — we only touch this caller's own line.
		idle, err := s.transition(ctx, line, models.StateIdle, nil, "")
		if err != nil {
			return CallView{}, err
		}
		return CallView{Home: idle.Home, State: idle.State}, nil
	default:
		return CallView{}, ErrNotActive
	}

	empty := s.removeParticipant(home, member)
	if !empty {
		// Only the dropping member leaves; others remain on the line, so the
		// call stays Active (never torn down) for the remaining participants
		// (Req 10.4). The participant set changed, so rebroadcast the roster to
		// BOTH the party-line house and the remote caller (Req 10.5).
		if err := s.broadcastOnTheLine(ctx, home); err != nil {
			return CallView{}, err
		}
		return s.viewOf(ctx, home)
	}

	// Last participant out on THIS home's side: close the room and return both
	// ends to Idle. The room belongs to the CALLEE (the end it was ensured
	// for), which is this home for an answerer hangup but the PEER for a caller
	// hangup — so close the room-OWNING home, not simply the hanging-up home,
	// or a caller hangup would try to close a room the caller never owned and
	// leave the real room (and the peer) up (PR-C1 / D-PR-C1).
	roomHome := s.roomOwnerFor(line.RoomName, home)
	if err := s.livekit.CloseRoom(ctx, roomHome); err != nil {
		return CallView{}, err
	}
	if err := s.endConnectedCall(ctx, line); err != nil {
		return CallView{}, err
	}
	return s.viewOf(ctx, home)
}

// endConnectedCall is the state half of the last-participant-out teardown of
// an Active call, shared by Hangup and the liveness sweep (PR-E7). The caller
// has already closed the room. It forgets the room owner, returns line and its
// peer (line.PeerHome, when set) to Idle, and clears and rebroadcasts the
// participant sets of both ends.
func (s *callService) endConnectedCall(ctx context.Context, line models.Line) error {
	s.forgetRoomOwner(line.RoomName)
	peer := line.PeerHome
	if _, err := s.transition(ctx, line, models.StateIdle, nil, ""); err != nil {
		return err
	}
	if peer != nil {
		if err := s.returnPeerToIdle(ctx, *peer); err != nil {
			return err
		}
	}
	// The call is over for both ends, so clear both participant sets and push
	// both (now empty) rosters (Req 10.5, 10.6, PR-D3). Without the push to
	// line.Home the hanging-up home's panel keeps showing its member until a
	// refresh. Without clearing the peer's set its members stay tracked as "on
	// the line": a later disconnect of that member (PR-E6) would try to hang up
	// an Idle line, and a later call from that home would never see its set
	// empty on hangup. Both lines are Idle with no peer by now, so each
	// broadcastOnTheLine reaches only its own home.
	s.mu.Lock()
	delete(s.onTheLine, line.Home)
	if peer != nil {
		delete(s.onTheLine, *peer)
	}
	s.mu.Unlock()
	if err := s.broadcastOnTheLine(ctx, line.Home); err != nil {
		return err
	}
	if peer == nil {
		return nil
	}
	return s.broadcastOnTheLine(ctx, *peer)
}

// leaveMachineOnHangup handles the caller hanging up (or being swept as dead)
// after a ring-out routed the call to the answering machine. line is the
// still-Dialing caller end. It reports done=true when it handled the hangup as
// the end of a voicemail, so the caller skips the ordinary ring-abort path.
//
// A voicemail is identified by this caller home being machine-active for the
// callee it is dialing. On a match it clears the bookkeeping and returns the
// caller's own line to Idle. It writes NO message: the message exists only if
// the caller's browser uploads the recording with its voicemail token, and the
// token deliberately stays valid after hangup (the browser uploads right after
// hanging up) until it is used or expires. An abandoned recording therefore
// leaves no message and no line state behind. A hangup with no matching
// voicemail returns done=false so the normal during-ring teardown runs
// unchanged.
func (s *callService) leaveMachineOnHangup(ctx context.Context, line models.Line) (CallView, bool, error) {
	// Only the Dialing caller end is at the machine; the callee line already
	// returned to Idle at ring-out.
	if line.State != models.StateDialing || line.PeerHome == nil {
		return CallView{}, false, nil
	}

	s.mu.Lock()
	callee, active := s.machineActive[line.Home]
	if active && callee == *line.PeerHome {
		delete(s.machineActive, line.Home)
	} else {
		active = false
	}
	s.mu.Unlock()
	if !active {
		return CallView{}, false, nil
	}

	// Drop the bookkeeping tied to the dial that routed to the machine. The
	// remembered dialing member must not leak into a later call, and the caller
	// was placed on its OWN home's on-the-line set at Dial time (PR-D3) —
	// remove it so a finished voicemail does not strand the caller on their own
	// roster. The callee's room was already released at ring-out.
	s.forgetDialingMember(line.Home)
	s.removeDialingCaller(ctx, line.Home)

	// Return the caller's own line to Idle (Dialing -> Idle). The callee line is
	// already Idle, so no peer cleanup is needed.
	idle, err := s.transition(ctx, line, models.StateIdle, nil, "")
	if err != nil {
		return CallView{}, true, err
	}
	return CallView{Home: idle.Home, State: idle.State}, true, nil
}

// hangupDuringRing tears down a call that was abandoned before it connected,
// from either end (Req 12.3, 12.4). line is the end the hangup arrived on and
// is known to be Dialing or Ringing.
//
// The callee's line is the one that holds the (pending) ring and the reserved
// room, so that is where the bell is silenced and the room released: for a
// Dialing hangup the callee is the peer; for a Ringing hangup the callee is
// this line's own home. Both ends are returned to Idle via the single validated
// write path (Dialing -> Idle and Ringing -> Idle are legal edges), and because
// returnPeerToIdle also silences the ring on the end it touches, the bell is
// stopped on the callee regardless of which side hung up.
func (s *callService) hangupDuringRing(ctx context.Context, line models.Line) (CallView, error) {
	// Identify the callee (ringing) home: the end whose reserved room is unused
	// and must be released.
	callee := line.Home
	if line.State == models.StateDialing && line.PeerHome != nil {
		callee = *line.PeerHome
	}

	// Release the unused room for the callee's line. A teardown error is
	// swallowed — the room may be a dial-time stub that was never really
	// created — so cleanup always leaves the machine in a safe, Idle state.
	_ = s.livekit.CloseRoom(ctx, callee)
	s.forgetRoomOwner(line.RoomName)
	// The call never connected; drop the remembered dialing member for
	// whichever end is the dialing caller so it cannot leak into a later call.
	// The dialing caller is this line's own home for a Dialing hangup, or the
	// peer for a Ringing hangup.
	s.forgetDialingMember(line.Home)
	if line.PeerHome != nil {
		s.forgetDialingMember(*line.PeerHome)
	}
	// The dialing member was placed on the caller home's own on-the-line set at
	// Dial time (PR-D3), so an abandoned dial must remove them and re-broadcast
	// the caller home's own (now-empty) roster — otherwise the abandoned dial
	// strands them on the roster. Identify the dialing caller home (the Dialing
	// end) and clear its participant set, then push its own roster.
	caller := line.Home
	if line.State == models.StateRinging && line.PeerHome != nil {
		caller = *line.PeerHome
	}
	s.removeDialingCaller(ctx, caller)
	// Silence the mechanical bell on every callee browser.
	s.bcast.StopRing(callee)

	// Return the end the hangup arrived on to Idle (Dialing -> Idle or
	// Ringing -> Idle).
	peer := line.PeerHome
	if _, err := s.transition(ctx, line, models.StateIdle, nil, ""); err != nil {
		return CallView{}, err
	}
	// Return the other end to Idle too; returnPeerToIdle also stops any ring
	// still pending on that side, covering the Dialing-hangup case where the
	// callee is the peer.
	if peer != nil {
		if err := s.returnPeerToIdle(ctx, *peer); err != nil {
			return CallView{}, err
		}
	}
	return s.viewOf(ctx, line.Home)
}

// OnRingTimeout fires when a line has rung for the ring timeout with no present
// member having answered. It hands the call to the answering machine and
// returns the callee's line to Idle (PR-F6):
//
//	IF lineOf(home).state = Ringing THEN
//	  offer <- StartVoicemail(home, callerHome, dialingMember)  // mint token
//	  setState(home, Idle)                                      // Ringing -> Idle
//	  MachineAnswered(callerHome, dialingMember, offer)         // to the caller's browser
//	END IF
//
// The guard is strict: the machine engages ONLY from a Ringing line. A line
// that has since been answered (Active), abandoned (Idle), or that is Busy is
// left untouched — so the answering machine NEVER engages on a Busy line (Req
// 14.6), and a race where a member picks up just as the timer fires does not
// double-route. A home with nobody present still rings until the timeout and
// reaches the machine the same way.
//
// The caller end stays Dialing (machine-active) while its browser plays the
// greeting and records; nothing is recorded server-side. The callee's room is
// released now since no one will join it. The caller's eventual hangup only
// returns the caller to Idle (leaveMachineOnHangup); the message is written by
// the browser's token-authenticated upload.
func (s *callService) OnRingTimeout(ctx context.Context, home models.HomeNumber) error {
	// The timer has fired; drop its registry entry so a later cancel is a
	// no-op.
	s.mu.Lock()
	delete(s.ringTimers, home)
	s.mu.Unlock()

	line, err := s.getLine(ctx, home)
	if err != nil {
		return err
	}
	// Machine engages ONLY from Ringing. Any other state (Active/Idle/Busy)
	// means the ring was already resolved or the line is owned by another call,
	// so there is nothing to route — in particular a Busy line is never routed
	// to the machine (Req 14.6).
	if line.State != models.StateRinging {
		return nil
	}

	caller := line.PeerHome

	// The ringing callee's room was reserved at Dial time; nobody will join it
	// now (the voicemail is recorded in the caller's browser), so release it.
	// Best-effort: a stale room also expires on its own.
	_ = s.livekit.CloseRoom(ctx, home)
	s.forgetRoomOwner(line.RoomName)

	// With no router wired, or no caller to offer a voicemail to, the machine
	// does not engage: just return the line to Idle so a timed-out ring never
	// wedges.
	var offer VoicemailOffer
	var member models.MemberID
	engaged := false
	if s.machine != nil && caller != nil {
		member, _ = s.peekDialingMember(*caller)
		o, err := s.machine.StartVoicemail(ctx, home, *caller, member)
		if err != nil {
			// A machine failure is non-fatal: still return the line to Idle so
			// the callee's line is freed, and surface the error.
			_, _ = s.transition(ctx, line, models.StateIdle, nil, "")
			s.bcast.StopRing(home)
			return err
		}
		offer, engaged = o, true
		// Mark the caller machine-active so its hangup (or the sweep) ends
		// the voicemail cleanly.
		s.mu.Lock()
		s.machineActive[*caller] = home
		s.mu.Unlock()
	}

	// Callee: Ringing -> Idle. The line is now free; the caller remains Dialing
	// (at the machine) until it hangs up.
	if _, err := s.transition(ctx, line, models.StateIdle, nil, ""); err != nil {
		return err
	}
	s.bcast.StopRing(home)
	if engaged {
		s.bcast.MachineAnswered(*caller, member, offer)
	}
	return nil
}

// LineState returns a home's current line state, treating a never-written line
// as Idle.
func (s *callService) LineState(ctx context.Context, home models.HomeNumber) (models.LineState, error) {
	line, err := s.getLine(ctx, home)
	if err != nil {
		return "", err
	}
	return line.State, nil
}

// MemberDisconnected runs the hangup path for a member whose presence
// connection closed (refresh, closed tab, reaped session), but only when that
// member is on the line: an Active participant or, since PR-D3, the dialing
// caller. Both are tracked in onTheLine[home]. On a 2-party call this returns
// both ends to Idle and closes the room; on a party line with others still on
// this home's side only this member drops.
//
// A member who is not on the line is a no-op. In particular a merely-present
// member of a Ringing callee home (the callee side has no participants until
// someone picks up) closing a tab does not cancel the ring. Busy lines are not
// handled here: a busy caller is never on the roster (the PR-E7 sweep covers
// them).
func (s *callService) MemberDisconnected(ctx context.Context, home models.HomeNumber, member models.MemberID) error {
	s.mu.Lock()
	_, onLine := s.onTheLine[home][member]
	s.mu.Unlock()
	if !onLine {
		return nil
	}
	_, err := s.Hangup(ctx, home, member)
	return err
}

// Snapshot returns a home's current line state and on-the-line roster, the
// same projection every call operation returns. The hub sends it to a newly
// opened connection (PR-E6).
func (s *callService) Snapshot(ctx context.Context, home models.HomeNumber) (CallView, error) {
	return s.viewOf(ctx, home)
}

// markPeerActive moves the caller side to Active once the callee answers so
// both ends of the call agree on the state and share the room.
func (s *callService) markPeerActive(ctx context.Context, peer models.HomeNumber, answeringHome models.HomeNumber, room string) error {
	peerLine, err := s.getLine(ctx, peer)
	if err != nil {
		return err
	}
	// The dialing caller moves Dialing -> Active. If the peer is not Dialing
	// (unexpected in this skeleton) leave it as-is rather than forcing an
	// illegal edge.
	if peerLine.State != models.StateDialing {
		return nil
	}
	home := answeringHome
	if _, err = s.transition(ctx, peerLine, models.StateActive, &home, room); err != nil {
		return err
	}
	// The call is now connected, so record the CALLER on its OWN home's
	// on-the-line set (PR-C1 / D-PR-C1). This gives both homes a symmetric
	// participant set: the answering home holds its answerer, the caller home
	// holds the dialing member. A hangup from EITHER end then removes that
	// end's member and, when that end's set empties, drives the
	// last-participant-out teardown on both ends. Without this the caller's
	// line had an empty set and a caller hangup never tore the call down
	// correctly. The dialing member is consumed (cleared) now that it is
	// tracked on the line's participant set.
	if callerMember, ok := s.takeDialingMember(peer); ok {
		s.addParticipant(peer, callerMember)
	}
	return nil
}

// returnPeerToIdle brings the other end of a torn-down call back to Idle. It
// tolerates a peer that is already Idle (the edge is a no-op) so a double
// hangup does not error.
func (s *callService) returnPeerToIdle(ctx context.Context, peer models.HomeNumber) error {
	peerLine, err := s.getLine(ctx, peer)
	if err != nil {
		return err
	}
	if peerLine.State == models.StateIdle {
		return nil
	}
	_, err = s.transition(ctx, peerLine, models.StateIdle, nil, "")
	if err != nil {
		return err
	}
	// Stop any ring still pending on the peer side (e.g. caller abandons).
	s.bcast.StopRing(peer)
	return nil
}

// broadcastOnTheLine refreshes the Who's_On_The_Line roster on BOTH ends of a
// call, but scopes each home STRICTLY to its OWN participant set. On a party
// line the conversation spans two homes — the house that picked up (which may
// have several members on the line) and the remote caller — so a change to the
// participant set must reach BOTH so each side's panel updates live (Req 10.5).
// Crucially, each home sees ONLY its own members (PR-D3 / D-PR-D3): the changed
// home is sent its own roster, and when the call is connected the PEER is sent
// the PEER's own roster — never one home's list to the other. (The prior
// behavior fanned the changed home's single roster to both homes, which leaked
// each home the OTHER home's members during a connected call.) The peer is read
// from the durable line so the broadcast follows the call even after the local
// caller moved from Dialing to Active.
func (s *callService) broadcastOnTheLine(ctx context.Context, home models.HomeNumber) error {
	members, err := s.onTheLineMembers(ctx, home)
	if err != nil {
		return err
	}
	s.bcast.BroadcastOnTheLine(home, members)

	line, err := s.getLine(ctx, home)
	if err != nil {
		return err
	}
	if line.PeerHome != nil && *line.PeerHome != home {
		peer := *line.PeerHome
		// Send the peer its OWN roster, not this home's — each home's panel
		// shows only its own members (PR-D3).
		peerMembers, err := s.onTheLineMembers(ctx, peer)
		if err != nil {
			return err
		}
		s.bcast.BroadcastOnTheLine(peer, peerMembers)
	}
	return nil
}

// viewOf builds the CallView for a home: its current line state plus the live
// on-the-line roster, resolved from present members so names are populated.
func (s *callService) viewOf(ctx context.Context, home models.HomeNumber) (CallView, error) {
	line, err := s.getLine(ctx, home)
	if err != nil {
		return CallView{}, err
	}
	members, err := s.onTheLineMembers(ctx, home)
	if err != nil {
		return CallView{}, err
	}
	return CallView{Home: home, State: line.State, OnTheLine: members}, nil
}

// onTheLineMembers resolves the on-the-line member ids for a home to full
// Member values using the present-members roster (the only member source the
// skeleton has). Ids with no matching present member are surfaced as id-only
// Members so the roster never silently drops a participant.
func (s *callService) onTheLineMembers(ctx context.Context, home models.HomeNumber) ([]models.Member, error) {
	s.mu.Lock()
	ids := make([]models.MemberID, 0, len(s.onTheLine[home]))
	for id := range s.onTheLine[home] {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	if len(ids) == 0 {
		return []models.Member{}, nil
	}

	byID := map[models.MemberID]models.Member{}
	if s.presence != nil {
		present, err := s.presence.WhosHome(ctx, home)
		if err != nil {
			return nil, err
		}
		for _, m := range present {
			byID[m.ID] = m
		}
	}

	members := make([]models.Member, 0, len(ids))
	for _, id := range ids {
		if m, ok := byID[id]; ok {
			members = append(members, m)
			continue
		}
		members = append(members, models.Member{ID: id, Home: home})
	}
	return members, nil
}

// addParticipant records a member as on the line for a home.
func (s *callService) addParticipant(home models.HomeNumber, member models.MemberID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.onTheLine[home]
	if set == nil {
		set = make(map[models.MemberID]struct{})
		s.onTheLine[home] = set
	}
	set[member] = struct{}{}
}

// removeParticipant drops a member from a home's on-the-line set and reports
// whether removing THAT member emptied the set (the last tracked participant on
// this home's side has hung up).
//
// It reports emptied=true ONLY when the member was actually present AND the set
// is now empty. A hangup from a member that was never on the line (an untracked
// member, or a home whose set was never populated) must NOT be read as "the set
// is empty, tear the call down": an absent member leaves the real remaining
// roster untouched, so it returns false. This guards the teardown decision
// against a false "empty" that would otherwise close the wrong room and strand
// the peer Active (the PR-C1 symptom when the caller was not tracked).
func (s *callService) removeParticipant(home models.HomeNumber, member models.MemberID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.onTheLine[home]
	if _, present := set[member]; !present {
		// The member was not on this home's line. Do not treat the (possibly
		// empty) set as freshly emptied by this hangup.
		return false
	}
	delete(set, member)
	if len(set) == 0 {
		delete(s.onTheLine, home)
		return true
	}
	return false
}

// removeDialingCaller clears the dialing caller from its OWN home's on-the-line
// set and re-broadcasts that home's own roster. It is called on the
// abandon/teardown paths (hangup during ring, pickup-admit revert, finished
// voicemail) so a dial that never connected — or whose voicemail ended —
// does not strand the dialing member on their own Who's_On_The_Line (PR-D3 /
// D-PR-D3).
//
// Before a call connects, the caller home's on-the-line set holds ONLY the
// dialing member (a competing dial from a housemate is blocked by the shared
// line, PR-D1, and participants are added to the caller side only at Dial time
// and on connect), so clearing the set removes exactly the stranded dialer. A
// broadcast error is swallowed on these best-effort cleanup paths so teardown
// always completes; the roster push is a UI refresh, not a state write.
func (s *callService) removeDialingCaller(ctx context.Context, caller models.HomeNumber) {
	s.mu.Lock()
	delete(s.onTheLine, caller)
	s.mu.Unlock()
	_ = s.broadcastOnTheLine(ctx, caller)
}

// rememberDialingMember records the member of a caller home who placed an
// outbound dial, so the caller can be added to its own home's on-the-line set
// when the callee answers (symmetric participant sets — PR-C1 / D-PR-C1).
func (s *callService) rememberDialingMember(home models.HomeNumber, member models.MemberID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialingMembers[home] = member
}

// peekDialingMember returns the remembered dialing member for a caller home
// WITHOUT clearing it. ok is false when no dial is in flight for the home.
// admitPickup uses it to admit the caller under its member id (PR-E5) while
// leaving the entry for markPeerActive to take.
func (s *callService) peekDialingMember(home models.HomeNumber) (models.MemberID, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	member, ok := s.dialingMembers[home]
	return member, ok
}

// takeDialingMember returns and clears the remembered dialing member for a
// caller home. ok is false when no dial is in flight for the home. It is
// consumed on connect (the member is then tracked on the on-the-line set) and
// cleared on abandon/teardown so a stale entry never leaks into a later call.
func (s *callService) takeDialingMember(home models.HomeNumber) (models.MemberID, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	member, ok := s.dialingMembers[home]
	if ok {
		delete(s.dialingMembers, home)
	}
	return member, ok
}

// forgetDialingMember clears any remembered dialing member for a caller home
// without returning it. Used on the abandon/teardown paths (hangup during ring,
// pickup-admit failure revert) so an in-flight dial that never connected does
// not leave a stale entry that could mis-track a later call.
func (s *callService) forgetDialingMember(home models.HomeNumber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.dialingMembers, home)
}

// rememberRoomOwner records the home whose line owns a call's room (the callee
// the room was ensured for), keyed by room name, so a teardown from either end
// can close the real room.
func (s *callService) rememberRoomOwner(room string, owner models.HomeNumber) {
	if room == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roomOwner[room] = owner
}

// roomOwnerFor returns the home that owns the given room. When the room was not
// tracked (e.g. a call whose dial predates this bookkeeping), it falls back to
// fallback — the hanging-up home — preserving the prior behavior for the
// answerer-hangup case where the hanging-up home IS the room owner.
func (s *callService) roomOwnerFor(room string, fallback models.HomeNumber) models.HomeNumber {
	s.mu.Lock()
	defer s.mu.Unlock()
	if owner, ok := s.roomOwner[room]; ok {
		return owner
	}
	return fallback
}

// forgetRoomOwner drops the room-owner entry once the room is closed so a
// later call that reuses the same room name is tracked afresh.
func (s *callService) forgetRoomOwner(room string) {
	if room == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.roomOwner, room)
}

// errInvalidTransition builds the error returned when a caller attempts an edge
// the machine forbids. It names both states so the cause is obvious in logs.
func errInvalidTransition(from, to models.LineState) error {
	return &invalidTransitionError{from: from, to: to}
}

type invalidTransitionError struct {
	from models.LineState
	to   models.LineState
}

func (e *invalidTransitionError) Error() string {
	return "partyline/services: illegal line transition " + string(e.from) + " -> " + string(e.to)
}

// Compile-time assertions.
var (
	_ CallService     = (*callService)(nil)
	_ CallBroadcaster = (*noopCallBroadcaster)(nil)
)
