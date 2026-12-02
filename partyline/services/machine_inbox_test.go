package services

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// inboxRig wires a MachineService over fresh in-memory stores plus a
// recording broadcaster so a test can drive ListMessages/PlayMessage/
// DeleteMessage and observe the message-waiting indicator transitions.
type inboxRig struct {
	svc      MachineService
	messages *inMemoryMessageStore
	storage  *fakeGreetingStorage
	bcast    *recordingMachineBroadcaster
}

func newInboxRig() *inboxRig {
	messages := newInMemoryMessageStore()
	storage := newFakeGreetingStorage()
	bcast := &recordingMachineBroadcaster{}
	svc := NewMachineService(newInMemoryGreetingStore(), messages, storage,
		WithMachineBroadcaster(bcast),
	)
	return &inboxRig{svc: svc, messages: messages, storage: storage, bcast: bcast}
}

// seedMessage writes one message into the inbox with real audio on the storage
// volume so PlayMessage can stream it back. It returns the stored message.
func (r *inboxRig) seedMessage(t *testing.T, home models.HomeNumber, body string, played bool) models.Message {
	t.Helper()
	path, err := r.storage.Save(context.Background(), home, "audio/ogg", io.NopCloser(stringReader(body)))
	if err != nil {
		t.Fatalf("seed storage: %v", err)
	}
	msg, err := r.messages.AddMessage(context.Background(), models.Message{
		Home:        home,
		StoragePath: path,
		Played:      played,
	})
	if err != nil {
		t.Fatalf("seed message: %v", err)
	}
	return msg
}

// stringReader avoids importing strings in this file for a one-liner; it wraps a
// string as an io.Reader over its bytes.
func stringReader(s string) io.Reader { return &byteReader{b: []byte(s)} }

type byteReader struct {
	b []byte
	i int
}

func (r *byteReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}

// TestListMessagesScopesToHome covers Requirement 15.1: listing returns only the
// owning home's messages and never leaks another home's inbox.
func TestListMessagesScopesToHome(t *testing.T) {
	const homeA = models.HomeNumber(10001)
	const homeB = models.HomeNumber(10002)
	ctx := context.Background()

	tests := []struct {
		name     string
		seedA    int
		seedB    int
		listHome models.HomeNumber
		wantLen  int
	}{
		{name: "empty inbox lists nothing", listHome: homeA, wantLen: 0},
		{name: "lists only home A", seedA: 2, seedB: 3, listHome: homeA, wantLen: 2},
		{name: "lists only home B", seedA: 2, seedB: 3, listHome: homeB, wantLen: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newInboxRig()
			for i := 0; i < tt.seedA; i++ {
				rig.seedMessage(t, homeA, "a", false)
			}
			for i := 0; i < tt.seedB; i++ {
				rig.seedMessage(t, homeB, "b", false)
			}

			got, err := rig.svc.ListMessages(ctx, tt.listHome)
			if err != nil {
				t.Fatalf("ListMessages: %v", err)
			}
			if len(got) != tt.wantLen {
				t.Fatalf("ListMessages returned %d, want %d", len(got), tt.wantLen)
			}
			for _, m := range got {
				if m.Home != tt.listHome {
					t.Fatalf("listed a message for home %d, want only %d", m.Home, tt.listHome)
				}
			}
		})
	}
}

// TestListMessagesInvalidHome asserts a bad home number is rejected before any
// store read.
func TestListMessagesInvalidHome(t *testing.T) {
	rig := newInboxRig()
	if _, err := rig.svc.ListMessages(context.Background(), models.HomeNumber(9999)); !errors.Is(err, ErrNumberNotInService) {
		t.Fatalf("ListMessages(bad home) err = %v, want ErrNumberNotInService", err)
	}
}

// TestPlayMessageMarksPlayedAndStreams covers Requirement 15.2: playing returns
// the recorded audio and marks the message played.
func TestPlayMessageMarksPlayedAndStreams(t *testing.T) {
	const home = models.HomeNumber(10001)
	ctx := context.Background()

	rig := newInboxRig()
	msg := rig.seedMessage(t, home, "hello there", false)

	rc, err := rig.svc.PlayMessage(ctx, home, msg.ID)
	if err != nil {
		t.Fatalf("PlayMessage: %v", err)
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read audio: %v", err)
	}
	if string(data) != "hello there" {
		t.Fatalf("played audio = %q, want %q", string(data), "hello there")
	}

	// The message is now played.
	played, err := rig.messages.GetMessage(ctx, home, msg.ID)
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if !played.Played {
		t.Fatalf("message not marked played after PlayMessage")
	}
}

// TestPlayMessageNotFound asserts a missing / foreign id yields ErrMessageNotFound
// and no audio is opened.
func TestPlayMessageNotFound(t *testing.T) {
	const home = models.HomeNumber(10001)
	rig := newInboxRig()

	if _, err := rig.svc.PlayMessage(context.Background(), home, "no-such-id"); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("PlayMessage(missing) err = %v, want ErrMessageNotFound", err)
	}
}

// TestDeleteMessageNotFound asserts a missing / foreign id yields ErrMessageNotFound.
func TestDeleteMessageNotFound(t *testing.T) {
	const home = models.HomeNumber(10001)
	rig := newInboxRig()

	if err := rig.svc.DeleteMessage(context.Background(), home, "no-such-id"); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("DeleteMessage(missing) err = %v, want ErrMessageNotFound", err)
	}
}

// TestMessageWaitingIndicatorTransitions is the core of Requirements 15.4 and
// 15.5: the message-waiting indicator stays SET while at least one unplayed
// message remains and CLEARS only when none do, under both play and delete. It
// is table-driven over a sequence of inbox operations, asserting the indicator
// value broadcast after each.
func TestMessageWaitingIndicatorTransitions(t *testing.T) {
	const home = models.HomeNumber(10001)
	ctx := context.Background()

	// op kinds exercised by the sequence.
	const (
		opPlay   = "play"
		opDelete = "delete"
	)

	type step struct {
		op          string // which message index to act on
		idx         int
		wantWaiting bool // indicator value expected after this op
	}

	tests := []struct {
		name  string
		seed  int // unplayed messages seeded up front
		steps []step
	}{
		{
			name: "playing every message clears the indicator",
			seed: 2,
			steps: []step{
				{op: opPlay, idx: 0, wantWaiting: true},  // one unplayed still remains
				{op: opPlay, idx: 1, wantWaiting: false}, // none remain -> cleared
			},
		},
		{
			name: "deleting every message clears the indicator",
			seed: 2,
			steps: []step{
				{op: opDelete, idx: 0, wantWaiting: true},  // one unplayed still remains
				{op: opDelete, idx: 1, wantWaiting: false}, // none remain -> cleared
			},
		},
		{
			name: "mixed play then delete clears only at the end",
			seed: 3,
			steps: []step{
				{op: opPlay, idx: 0, wantWaiting: true},
				{op: opDelete, idx: 1, wantWaiting: true},
				{op: opPlay, idx: 2, wantWaiting: false},
			},
		},
		{
			name: "single message: playing it clears immediately",
			seed: 1,
			steps: []step{
				{op: opPlay, idx: 0, wantWaiting: false},
			},
		},
		{
			name: "single message: deleting it clears immediately",
			seed: 1,
			steps: []step{
				{op: opDelete, idx: 0, wantWaiting: false},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newInboxRig()
			ids := make([]string, 0, tt.seed)
			for i := 0; i < tt.seed; i++ {
				ids = append(ids, rig.seedMessage(t, home, "msg", false).ID)
			}

			for i, st := range tt.steps {
				var err error
				switch st.op {
				case opPlay:
					var rc io.ReadCloser
					rc, err = rig.svc.PlayMessage(ctx, home, ids[st.idx])
					if rc != nil {
						_ = rc.Close()
					}
				case opDelete:
					err = rig.svc.DeleteMessage(ctx, home, ids[st.idx])
				}
				if err != nil {
					t.Fatalf("step %d (%s): %v", i, st.op, err)
				}

				waiting, set := rig.bcast.lastWaiting(home)
				if !set {
					t.Fatalf("step %d (%s): no message-waiting broadcast", i, st.op)
				}
				if waiting != st.wantWaiting {
					t.Fatalf("step %d (%s): indicator = %v, want %v", i, st.op, waiting, st.wantWaiting)
				}

				// Cross-check: the broadcast value matches the live unplayed count.
				unplayed := rig.messages.unplayedCount(home)
				if (unplayed > 0) != waiting {
					t.Fatalf("step %d: indicator %v disagrees with unplayed count %d", i, waiting, unplayed)
				}
			}
		})
	}
}

// TestDeleteMessageRemovesFromInbox asserts delete actually removes the row so a
// later list no longer returns it (Req 15.3).
func TestDeleteMessageRemovesFromInbox(t *testing.T) {
	const home = models.HomeNumber(10001)
	ctx := context.Background()

	rig := newInboxRig()
	keep := rig.seedMessage(t, home, "keep", false)
	drop := rig.seedMessage(t, home, "drop", false)

	if err := rig.svc.DeleteMessage(ctx, home, drop.ID); err != nil {
		t.Fatalf("DeleteMessage: %v", err)
	}
	got, err := rig.svc.ListMessages(ctx, home)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(got) != 1 || got[0].ID != keep.ID {
		t.Fatalf("after delete inbox = %+v, want only %q", got, keep.ID)
	}
	if _, err := rig.messages.GetMessage(ctx, home, drop.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted message still present: %v", err)
	}
}
