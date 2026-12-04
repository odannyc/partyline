package services

import (
	"context"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
)

// Tests for PR-E6 / D-PR-E6: a member whose presence connection closes while on
// the line is hung up immediately (MemberDisconnected), while a member who is
// merely present (e.g. in a home being rung) is left alone.

// TestMemberDisconnectedActiveTwoPartyEndsCall covers a refresh during an
// Active 2-party call from either end: both lines return to Idle and the call's
// room (the callee's) closes once. Afterwards the other party's disconnect is a
// no-op, which proves the teardown cleared both ends' participant sets.
func TestMemberDisconnectedActiveTwoPartyEndsCall(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")
	const answerer = models.MemberID("m-callee")

	tests := []struct {
		name       string
		dropHome   models.HomeNumber
		dropMember models.MemberID
		otherHome  models.HomeNumber
		other      models.MemberID
	}{
		{name: "answerer refreshes", dropHome: callee, dropMember: answerer, otherHome: caller, other: callerMember},
		{name: "caller refreshes", dropHome: caller, dropMember: callerMember, otherHome: callee, other: answerer},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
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

			if err := rig.svc.MemberDisconnected(ctx, tc.dropHome, tc.dropMember); err != nil {
				t.Fatalf("MemberDisconnected: %v", err)
			}

			for _, h := range []models.HomeNumber{caller, callee} {
				if got := rig.lines.stateOf(h); got != models.StateIdle {
					t.Fatalf("line %d = %s, want Idle", h, got)
				}
				if s, ok := rig.bcast.lastCallState(h); !ok || s != models.StateIdle {
					t.Fatalf("last CALL_STATE(%d) = %v (ok=%v), want Idle", h, s, ok)
				}
			}
			if got := rig.rooms.closedFor(callee); got != 1 {
				t.Fatalf("CloseRoom(callee) = %d, want 1", got)
			}
			// The other end's roster was pushed empty when the call ended.
			if roster, ok := rig.bcast.lastOnTheLine(tc.otherHome); !ok || len(roster) != 0 {
				t.Fatalf("last ON_THE_LINE(%d) = %v (ok=%v), want empty", tc.otherHome, roster, ok)
			}

			// The other party is no longer on the line, so their later
			// disconnect is a no-op (no error from hanging up an Idle line).
			if err := rig.svc.MemberDisconnected(ctx, tc.otherHome, tc.other); err != nil {
				t.Fatalf("MemberDisconnected(other) after teardown: %v, want nil", err)
			}
			if got := rig.rooms.closedFor(callee); got != 1 {
				t.Fatalf("CloseRoom(callee) after other disconnect = %d, want still 1", got)
			}
		})
	}
}

// TestHangupConnectedCallClearsBothRosters covers Req 10.5, 10.6 and PR-D3: when
// either end of a connected 2-party call hangs up, BOTH homes are pushed an
// empty ON_THE_LINE. Before the fix only the peer's roster was rebroadcast, so
// the hanging-up home kept showing its member until a refresh.
func TestHangupConnectedCallClearsBothRosters(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")
	const answerer = models.MemberID("m-callee")

	tests := []struct {
		name       string
		hangHome   models.HomeNumber
		hangMember models.MemberID
		peerHome   models.HomeNumber
	}{
		{name: "caller hangs up", hangHome: caller, hangMember: callerMember, peerHome: callee},
		{name: "answerer hangs up", hangHome: callee, hangMember: answerer, peerHome: caller},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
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
			if _, err := rig.svc.Hangup(ctx, tc.hangHome, tc.hangMember); err != nil {
				t.Fatalf("Hangup: %v", err)
			}

			for _, h := range []models.HomeNumber{tc.hangHome, tc.peerHome} {
				if roster, ok := rig.bcast.lastOnTheLine(h); !ok || len(roster) != 0 {
					t.Fatalf("last ON_THE_LINE(%d) = %v (ok=%v), want empty", h, roster, ok)
				}
			}
		})
	}
}

// TestMemberDisconnectedPartyLineDropsOnlyThatMember covers a disconnect on a
// party line where another member of the same home remains: only the dropping
// member leaves, the call stays Active on both ends, and the room stays open.
func TestMemberDisconnectedPartyLineDropsOnlyThatMember(t *testing.T) {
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
	if _, err := rig.svc.Pickup(ctx, callee, b1.ID); err != nil {
		t.Fatalf("Pickup(b1): %v", err)
	}
	if _, err := rig.svc.Pickup(ctx, callee, b2.ID); err != nil {
		t.Fatalf("Pickup(b2): %v", err)
	}

	if err := rig.svc.MemberDisconnected(ctx, callee, b1.ID); err != nil {
		t.Fatalf("MemberDisconnected(b1): %v", err)
	}

	if got := rig.lines.stateOf(callee); got != models.StateActive {
		t.Fatalf("callee line = %s, want Active (b2 remains)", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateActive {
		t.Fatalf("caller line = %s, want Active", got)
	}
	if got := rig.rooms.closedFor(callee); got != 0 {
		t.Fatalf("CloseRoom(callee) = %d, want 0", got)
	}
	view, err := rig.svc.Snapshot(ctx, callee)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if ids := onLineIDs(view.OnTheLine); len(ids) != 1 || !ids[b2.ID] {
		t.Fatalf("callee roster = %v, want only b2", ids)
	}
}

// TestMemberDisconnectedNonParticipantInRingingHomeIsNoop covers a present
// member of a ringing callee home closing a tab: they are not on the line, so
// the ring continues untouched (no StopRing, no room closed, both lines keep
// their Dialing/Ringing states).
func TestMemberDisconnectedNonParticipantInRingingHomeIsNoop(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")
	const housemate = models.MemberID("m-callee")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		caller: {{ID: callerMember, Home: caller, Name: "Ann"}},
		callee: {{ID: housemate, Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, caller)
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, callerMember, callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}

	if err := rig.svc.MemberDisconnected(ctx, callee, housemate); err != nil {
		t.Fatalf("MemberDisconnected(housemate): %v", err)
	}

	if got := rig.lines.stateOf(callee); got != models.StateRinging {
		t.Fatalf("callee line = %s, want Ringing (ring must not be cancelled)", got)
	}
	if got := rig.lines.stateOf(caller); got != models.StateDialing {
		t.Fatalf("caller line = %s, want Dialing", got)
	}
	if got := rig.bcast.stopRingsFor(callee); got != 0 {
		t.Fatalf("StopRing(callee) = %d, want 0", got)
	}
	if got := rig.rooms.closedFor(callee); got != 0 {
		t.Fatalf("CloseRoom(callee) = %d, want 0", got)
	}
}

// TestMemberDisconnectedDialingCallerAbandons covers the dialing caller
// refreshing while the callee is still ringing: the caller is on the line
// (since PR-D3), so the dial is abandoned, both ends return to Idle, and the
// callee's bell is silenced.
func TestMemberDisconnectedDialingCallerAbandons(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	const callerMember = models.MemberID("m-caller")

	rig := newCallTestRig(t, map[models.HomeNumber][]models.Member{
		caller: {{ID: callerMember, Home: caller, Name: "Ann"}},
		callee: {{ID: "m-callee", Home: callee, Name: "Al"}},
	})
	rig.seedHomeNumber(t, caller)
	rig.seedHomeNumber(t, callee)
	ctx := context.Background()

	if _, err := rig.svc.Dial(ctx, caller, callerMember, callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}

	if err := rig.svc.MemberDisconnected(ctx, caller, callerMember); err != nil {
		t.Fatalf("MemberDisconnected(caller): %v", err)
	}

	if got := rig.lines.stateOf(caller); got != models.StateIdle {
		t.Fatalf("caller line = %s, want Idle", got)
	}
	if got := rig.lines.stateOf(callee); got != models.StateIdle {
		t.Fatalf("callee line = %s, want Idle", got)
	}
	if got := rig.bcast.stopRingsFor(callee); got == 0 {
		t.Fatal("StopRing(callee) never sent, want the bell silenced")
	}
}

// TestDisconnectHookWiredThroughPresence wires a real presence service to a
// real call service the way main.go does (SetHangupHook ->
// MemberDisconnected) and proves both disconnect paths end an Active call:
// Leave (a browser refresh closes the socket) and Reap (a session that stopped
// heartbeating).
func TestDisconnectHookWiredThroughPresence(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	ann := models.Member{ID: "m-caller", Home: caller, Name: "Ann"}
	al := models.Member{ID: "m-callee", Home: callee, Name: "Al"}

	tests := []struct {
		name       string
		disconnect func(t *testing.T, p *presenceService, advance func(time.Duration))
	}{
		{
			name: "leave (refresh) hangs up",
			disconnect: func(t *testing.T, p *presenceService, _ func(time.Duration)) {
				if err := p.Leave(context.Background(), "conn-al"); err != nil {
					t.Fatalf("Leave: %v", err)
				}
			},
		},
		{
			name: "reaped session hangs up",
			disconnect: func(t *testing.T, p *presenceService, advance func(time.Duration)) {
				// Ann keeps heartbeating; Al goes silent past the timeout.
				advance(20 * time.Second)
				if err := p.Heartbeat(context.Background(), "conn-ann"); err != nil {
					t.Fatalf("Heartbeat: %v", err)
				}
				advance(20 * time.Second)
				if _, err := p.Reap(context.Background()); err != nil {
					t.Fatalf("Reap: %v", err)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1_700_000_000, 0)
			clock := func() time.Time { return now }
			sessions := newFakeSessionStore(clock)
			sessions.seedMember(ann)
			sessions.seedMember(al)
			presence := newPresenceService(sessions, withClock(clock), WithPresenceTimeout(30*time.Second))

			lines := newFakeLineStore()
			homes := newFakeHomeStore()
			rooms := &fakeRoomController{}
			bcast := &recordingCallBroadcaster{}
			call := NewCallService(lines, homes, rooms, WithPresenceLookup(presence), WithCallBroadcaster(bcast))
			homes.homes[caller] = models.Home{Number: caller}
			homes.homes[callee] = models.Home{Number: callee}

			presence.SetHangupHook(func(ctx context.Context, home models.HomeNumber, member models.MemberID) {
				if err := call.MemberDisconnected(ctx, home, member); err != nil {
					t.Errorf("MemberDisconnected(%d, %s): %v", home, member, err)
				}
			})

			ctx := context.Background()
			if err := presence.Join(ctx, caller, ann.ID, "conn-ann"); err != nil {
				t.Fatalf("Join(ann): %v", err)
			}
			if err := presence.Join(ctx, callee, al.ID, "conn-al"); err != nil {
				t.Fatalf("Join(al): %v", err)
			}
			if _, err := call.Dial(ctx, caller, ann.ID, callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			if _, err := call.Pickup(ctx, callee, al.ID); err != nil {
				t.Fatalf("Pickup: %v", err)
			}

			tc.disconnect(t, presence, func(d time.Duration) { now = now.Add(d) })

			for _, h := range []models.HomeNumber{caller, callee} {
				if got := lines.stateOf(h); got != models.StateIdle {
					t.Fatalf("line %d = %s, want Idle after disconnect", h, got)
				}
			}
			if got := rooms.closedFor(callee); got != 1 {
				t.Fatalf("CloseRoom(callee) = %d, want 1", got)
			}
		})
	}
}
