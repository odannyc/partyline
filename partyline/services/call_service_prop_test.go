package services

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/odannyc/partyline/partyline/models"
)

// inertRingTimer is a ring timer that never fires, so the ring-out path (the
// answering machine) stays out of this state machine; ring-out has its own
// tests. Stop is a no-op.
type inertRingTimer struct{}

func (inertRingTimer) Stop() bool { return true }

// lineOf returns a home's stored line, treating an unwritten line as Idle (the
// service's convention).
func lineOf(lines *fakeLineStore, home models.HomeNumber) models.Line {
	line, err := lines.GetLine(context.Background(), home)
	if err != nil || line.State == "" {
		return models.Line{Home: home, State: models.StateIdle}
	}
	return line
}

func describeLine(l models.Line) string {
	if l.PeerHome == nil {
		return fmt.Sprintf("%d:%s(peer=nil)", l.Home, l.State)
	}
	return fmt.Sprintf("%d:%s(peer=%d)", l.Home, l.State, *l.PeerHome)
}

// checkOneCallPerLine asserts design Property 1 on the stored lines: each
// non-Idle line belongs to exactly one call, and the two ends of every call
// point at each other. Concretely:
//   - Dialing h -> peer p is Ringing with peer h
//   - Ringing h -> peer p is Dialing with peer h
//   - Active  h -> peer p is Active with peer h
//   - Busy    h -> peer p is some other home that is not in a call with h
//
// Because a line has one peer and the pairing is symmetric, no home's line can
// be held by two distinct calls at once.
func checkOneCallPerLine(t *rapid.T, lines *fakeLineStore, homes []models.HomeNumber) {
	for _, h := range homes {
		l := lineOf(lines, h)
		if l.State == models.StateIdle {
			continue
		}
		if l.PeerHome == nil {
			t.Fatalf("Property 1: non-Idle line has no peer: %s", describeLine(l))
		}
		p := *l.PeerHome
		if p == h {
			t.Fatalf("Property 1: line is its own peer: %s", describeLine(l))
		}
		pl := lineOf(lines, p)
		pointsBack := pl.PeerHome != nil && *pl.PeerHome == h
		var want models.LineState
		switch l.State {
		case models.StateDialing:
			want = models.StateRinging
		case models.StateRinging:
			want = models.StateDialing
		case models.StateActive:
			want = models.StateActive
		case models.StateBusy:
			// Two parked busy callers may point at each other (A got busy
			// dialing B while B was parked Busy); neither owns a call. The
			// violation is a live call end pointing back at the busy caller.
			if pointsBack && pl.State != models.StateBusy {
				t.Fatalf("Property 1: busy caller owns the callee's line: %s / %s", describeLine(l), describeLine(pl))
			}
			continue
		default:
			t.Fatalf("unknown line state %q", l.State)
		}
		if pl.State != want || !pointsBack {
			t.Fatalf("Property 1: call ends disagree: %s, want peer %s with peer=%d, got %s", describeLine(l), want, h, describeLine(pl))
		}
	}
}

// TestProp_CallLineStateMachine drives random sequences of Dial, Pickup,
// Hangup, and MemberDisconnected across three homes with two present members
// each, and checks after every step that each home's single line is owned by
// at most one call (Property 1). Each action also checks its own contract:
//   - a dial to a non-Idle line is classified Busy and leaves the callee's
//     line untouched; a dial between two Idle homes rings the callee;
//   - a present member picking up an Active line joins the call: no error
//     (never Busy), the line stays Active, and the member is on the line
//     (Property 2).
//
// Ring timers never fire here, so ring-out to the answering machine is out of
// scope (it has its own tests).
//
// Design Properties 1 (One line per home) and 2 (Party line is not busy).
// Requirements 10.1, 11.1, 11.2, 11.3, 11.4, 11.5.
func TestProp_CallLineStateMachine(t *testing.T) {
	homes := []models.HomeNumber{10001, 10002, 10003}

	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		present := map[models.HomeNumber][]models.Member{}
		var members []models.Member
		for _, h := range homes {
			for _, suffix := range []string{"a", "b"} {
				m := models.Member{ID: models.MemberID(fmt.Sprintf("%d-%s", h, suffix)), Home: h, Name: suffix}
				present[h] = append(present[h], m)
				members = append(members, m)
			}
		}

		lines := newFakeLineStore()
		homeStore := newFakeHomeStore()
		for _, h := range homes {
			homeStore.homes[h] = models.Home{Number: h}
		}
		svc := newCallService(lines, homeStore, &fakeRoomController{},
			WithPresenceLookup(&fakePresence{byHome: present}),
			WithCallBroadcaster(&recordingCallBroadcaster{}),
			WithRingTimeout(20*time.Second),
			withRingTimer(func(time.Duration, func()) ringTimer { return inertRingTimer{} }),
		)

		t.Repeat(map[string]func(*rapid.T){
			"dial": func(t *rapid.T) {
				m := rapid.SampledFrom(members).Draw(t, "caller")
				to := rapid.SampledFrom(homes).Draw(t, "callee")
				from := m.Home
				fromBefore, toBefore := lineOf(lines, from), lineOf(lines, to)

				_, err := svc.Dial(ctx, from, m.ID, to)
				switch {
				case from == to:
					if !errors.Is(err, ErrSelfDial) {
						t.Fatalf("self-dial err = %v, want ErrSelfDial", err)
					}
				case fromBefore.State != models.StateIdle:
					if !errors.Is(err, ErrLineInUse) {
						t.Fatalf("dial from %s: err = %v, want ErrLineInUse", describeLine(fromBefore), err)
					}
				case toBefore.State != models.StateIdle:
					// Property 1 / Req 11.3-11.4: a competing dial is Busy and the
					// existing call on the callee's line is undisturbed.
					if !errors.Is(err, ErrLineBusy) {
						t.Fatalf("dial into %s: err = %v, want ErrLineBusy", describeLine(toBefore), err)
					}
					if after := lineOf(lines, to); describeLine(after) != describeLine(toBefore) {
						t.Fatalf("busy dial disturbed the callee line: %s -> %s", describeLine(toBefore), describeLine(after))
					}
					if st := lineOf(lines, from).State; st != models.StateBusy {
						t.Fatalf("busy caller line = %s, want Busy", st)
					}
				default:
					if err != nil {
						t.Fatalf("dial %d -> %d between Idle lines: %v", from, to, err)
					}
					if st := lineOf(lines, to).State; st != models.StateRinging {
						t.Fatalf("callee line = %s after dial, want Ringing", st)
					}
				}
			},
			"pickup": func(t *rapid.T) {
				m := rapid.SampledFrom(members).Draw(t, "member")
				before := lineOf(lines, m.Home)

				view, err := svc.Pickup(ctx, m.Home, m.ID)
				switch before.State {
				case models.StateActive:
					// Property 2: joining an Active line is never Busy.
					if err != nil {
						t.Fatalf("Property 2: present member %s picking up %s got %v, want to join", m.ID, describeLine(before), err)
					}
					if view.State != models.StateActive {
						t.Fatalf("Property 2: line left Active after a join: %s", view.State)
					}
					if !onLineHas(view.OnTheLine, m.ID) {
						t.Fatalf("Property 2: %s joined but is not on the line %v", m.ID, onLineIDs(view.OnTheLine))
					}
				case models.StateRinging:
					if err != nil {
						t.Fatalf("answering %s: %v", describeLine(before), err)
					}
					if view.State != models.StateActive {
						t.Fatalf("answered line = %s, want Active", view.State)
					}
				default:
					if !errors.Is(err, ErrNotRinging) {
						t.Fatalf("pickup on %s: err = %v, want ErrNotRinging", describeLine(before), err)
					}
				}
			},
			"hangup": func(t *rapid.T) {
				m := rapid.SampledFrom(members).Draw(t, "member")
				before := lineOf(lines, m.Home)
				_, err := svc.Hangup(ctx, m.Home, m.ID)
				if before.State == models.StateIdle {
					if !errors.Is(err, ErrNotActive) {
						t.Fatalf("hangup on Idle line: err = %v, want ErrNotActive", err)
					}
				} else if err != nil {
					t.Fatalf("hangup on %s: %v", describeLine(before), err)
				}
			},
			"disconnect": func(t *rapid.T) {
				m := rapid.SampledFrom(members).Draw(t, "member")
				if err := svc.MemberDisconnected(ctx, m.Home, m.ID); err != nil {
					t.Fatalf("MemberDisconnected(%s): %v", m.ID, err)
				}
			},
			"": func(t *rapid.T) {
				checkOneCallPerLine(t, lines, homes)
			},
		})
	})
}
