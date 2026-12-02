package services

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
)

// Tests for PR-F6 / D-PR-F6: the voicemail token lifecycle, the greeting
// download and message upload it authorizes, and the abandoned-recording case
// with the real machine service wired into the call service.

// voicemailRig wires a concrete machineService over in-memory stores, a fake
// storage volume, a recording message-waiting broadcaster, and a manual clock.
type voicemailRig struct {
	svc       *machineService
	greetings *inMemoryGreetingStore
	messages  *inMemoryMessageStore
	storage   *fakeGreetingStorage
	bcast     *recordingMachineBroadcaster

	cmu   sync.Mutex
	clock time.Time
}

var voicemailEpoch = time.Date(2025, 10, 31, 23, 0, 0, 0, time.UTC)

func newVoicemailRig() *voicemailRig {
	rig := &voicemailRig{
		greetings: newInMemoryGreetingStore(),
		messages:  newInMemoryMessageStore(),
		storage:   newFakeGreetingStorage(),
		bcast:     &recordingMachineBroadcaster{},
		clock:     voicemailEpoch,
	}
	rig.svc = newMachineService(rig.greetings, rig.messages, rig.storage,
		WithMachineBroadcaster(rig.bcast),
		WithMachineClock(rig.now),
	)
	return rig
}

func (r *voicemailRig) now() time.Time {
	r.cmu.Lock()
	defer r.cmu.Unlock()
	return r.clock
}

func (r *voicemailRig) advance(d time.Duration) {
	r.cmu.Lock()
	defer r.cmu.Unlock()
	r.clock = r.clock.Add(d)
}

// recordGreeting stores a greeting for home through the real SaveGreeting path.
func (r *voicemailRig) recordGreeting(t *testing.T, home models.HomeNumber, body string) {
	t.Helper()
	if _, err := r.svc.SaveGreeting(context.Background(), home, "audio/webm", strings.NewReader(body)); err != nil {
		t.Fatalf("SaveGreeting: %v", err)
	}
}

func (r *voicemailRig) mint(t *testing.T, callee, caller models.HomeNumber, member models.MemberID) VoicemailOffer {
	t.Helper()
	offer, err := r.svc.StartVoicemail(context.Background(), callee, caller, member)
	if err != nil {
		t.Fatalf("StartVoicemail: %v", err)
	}
	return offer
}

func clip(body string) VoicemailUpload {
	return VoicemailUpload{ContentType: "audio/webm;codecs=opus", Audio: strings.NewReader(body)}
}

var urlSafeToken = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// TestVoicemailTokenLifecycle: a minted token is a 256-bit URL-safe value bound
// to the callee; the greeting download does not consume it; the first upload
// writes exactly one message (FromHome = caller) and sets message-waiting; a
// second upload with the same token is rejected with no write.
func TestVoicemailTokenLifecycle(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	ctx := context.Background()
	rig := newVoicemailRig()
	rig.recordGreeting(t, callee, "hello-greeting")

	offer := rig.mint(t, callee, caller, "m-caller")
	if !urlSafeToken.MatchString(offer.Token) {
		t.Fatalf("token %q is not 43 URL-safe characters", offer.Token)
	}
	if other := rig.mint(t, callee, caller, "m-caller"); other.Token == offer.Token {
		t.Fatalf("two mints returned the same token")
	}
	if offer.CalleeHome != callee || offer.MaxSeconds != models.MaxMessageSeconds || !offer.HasGreeting {
		t.Fatalf("offer = %+v", offer)
	}
	if want := voicemailEpoch.Add(VoicemailTokenTTL); !offer.ExpiresAt.Equal(want) {
		t.Fatalf("ExpiresAt = %v, want %v", offer.ExpiresAt, want)
	}
	if VoicemailTokenTTL <= time.Duration(models.MaxMessageSeconds)*time.Second {
		t.Fatalf("VoicemailTokenTTL %v leaves no margin over the max message length", VoicemailTokenTTL)
	}

	// The greeting can be fetched (twice) without spending the token.
	for i := 0; i < 2; i++ {
		audio, ct, err := rig.svc.VoicemailGreeting(ctx, offer.Token)
		if err != nil {
			t.Fatalf("VoicemailGreeting #%d: %v", i+1, err)
		}
		body, _ := io.ReadAll(audio)
		_ = audio.Close()
		if string(body) != "hello-greeting" || ct != "audio/webm" {
			t.Fatalf("greeting = %q (%s), want hello-greeting (audio/webm)", body, ct)
		}
	}

	msg, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("the-message"))
	if err != nil {
		t.Fatalf("LeaveVoicemail: %v", err)
	}
	if msg.Home != callee || msg.FromHome == nil || *msg.FromHome != caller || msg.Played {
		t.Fatalf("message = %+v, want unplayed for %d from %d", msg, callee, caller)
	}
	if n := rig.messages.count(callee); n != 1 {
		t.Fatalf("callee inbox = %d messages, want 1", n)
	}
	if n := rig.messages.count(caller); n != 0 {
		t.Fatalf("caller inbox = %d messages, want 0", n)
	}
	audio, err := rig.storage.Open(ctx, msg.StoragePath)
	if err != nil {
		t.Fatalf("open stored message: %v", err)
	}
	if body, _ := io.ReadAll(audio); string(body) != "the-message" {
		t.Fatalf("stored message = %q", body)
	}
	if rig.storage.types[msg.StoragePath] != "audio/webm" {
		t.Fatalf("stored content type = %q, want normalized audio/webm", rig.storage.types[msg.StoragePath])
	}
	if waiting, ok := rig.bcast.lastWaiting(callee); !ok || !waiting {
		t.Fatalf("message-waiting for callee = %v (pushed=%v), want true", waiting, ok)
	}

	// Replay: rejected as gone, nothing written.
	saved := rig.storage.savedCount()
	if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("again")); !errors.Is(err, ErrVoicemailGone) {
		t.Fatalf("replayed upload err = %v, want ErrVoicemailGone", err)
	}
	if rig.messages.count(callee) != 1 || rig.storage.savedCount() != saved {
		t.Fatalf("replay wrote: messages=%d saved=%d", rig.messages.count(callee), rig.storage.savedCount())
	}
	// A spent token no longer opens the greeting either.
	if _, _, err := rig.svc.VoicemailGreeting(ctx, offer.Token); !errors.Is(err, ErrVoicemailGone) {
		t.Fatalf("greeting with spent token err = %v, want ErrVoicemailGone", err)
	}
}

// TestVoicemailExpiredAndUnknownTokens: an expired token is gone (410) and an
// unknown one not found (404); neither writes anything.
func TestVoicemailExpiredAndUnknownTokens(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	ctx := context.Background()
	rig := newVoicemailRig()
	rig.recordGreeting(t, callee, "g")
	savedBefore := rig.storage.savedCount()

	offer := rig.mint(t, callee, caller, "m-caller")
	rig.advance(VoicemailTokenTTL - time.Millisecond)
	if _, _, err := rig.svc.VoicemailGreeting(ctx, offer.Token); err != nil {
		t.Fatalf("greeting just before expiry: %v", err)
	}
	rig.advance(time.Millisecond)

	if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("late")); !errors.Is(err, ErrVoicemailGone) {
		t.Fatalf("expired upload err = %v, want ErrVoicemailGone", err)
	}
	if _, _, err := rig.svc.VoicemailGreeting(ctx, offer.Token); !errors.Is(err, ErrVoicemailGone) {
		t.Fatalf("expired greeting err = %v, want ErrVoicemailGone", err)
	}
	for _, token := range []string{"", "not-a-real-token"} {
		if _, err := rig.svc.LeaveVoicemail(ctx, token, clip("x")); !errors.Is(err, ErrVoicemailNotFound) {
			t.Fatalf("upload with %q err = %v, want ErrVoicemailNotFound", token, err)
		}
		if _, _, err := rig.svc.VoicemailGreeting(ctx, token); !errors.Is(err, ErrVoicemailNotFound) {
			t.Fatalf("greeting with %q err = %v, want ErrVoicemailNotFound", token, err)
		}
	}
	if rig.messages.count(callee) != 0 || rig.storage.savedCount() != savedBefore {
		t.Fatalf("rejected tokens wrote: messages=%d saved=%d", rig.messages.count(callee), rig.storage.savedCount())
	}
	if _, ok := rig.bcast.lastWaiting(callee); ok {
		t.Fatalf("message-waiting pushed for a rejected upload")
	}

	// Long after expiry the entry is pruned on the next mint: then unknown.
	rig.advance(voicemailTombstone + time.Second)
	rig.mint(t, callee, caller, "m-caller")
	if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("x")); !errors.Is(err, ErrVoicemailNotFound) {
		t.Fatalf("pruned token err = %v, want ErrVoicemailNotFound", err)
	}
}

// TestVoicemailNoGreeting: HasGreeting is false and the greeting download is
// ErrNoGreeting when the callee never recorded one; the token stays usable.
func TestVoicemailNoGreeting(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	ctx := context.Background()
	rig := newVoicemailRig()

	offer := rig.mint(t, callee, caller, "m-caller")
	if offer.HasGreeting {
		t.Fatalf("HasGreeting = true for a home with no greeting")
	}
	if _, _, err := rig.svc.VoicemailGreeting(ctx, offer.Token); !errors.Is(err, ErrNoGreeting) {
		t.Fatalf("greeting err = %v, want ErrNoGreeting", err)
	}
	if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("msg")); err != nil {
		t.Fatalf("upload after missing greeting: %v", err)
	}
}

// TestVoicemailUploadValidation: a bad payload is rejected before anything is
// written and does not spend the token.
func TestVoicemailUploadValidation(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	maxLen := time.Duration(models.MaxMessageSeconds) * time.Second

	tests := []struct {
		name string
		up   VoicemailUpload
		want error
	}{
		{name: "non-audio type", up: VoicemailUpload{ContentType: "text/plain", Audio: strings.NewReader("x")}, want: ErrVoicemailUnsupportedType},
		{name: "missing type", up: VoicemailUpload{Audio: strings.NewReader("x")}, want: ErrVoicemailUnsupportedType},
		{name: "empty body", up: VoicemailUpload{ContentType: "audio/webm", Audio: strings.NewReader("")}, want: ErrVoicemailEmpty},
		{name: "nil body", up: VoicemailUpload{ContentType: "audio/webm"}, want: ErrVoicemailEmpty},
		{name: "too large", up: VoicemailUpload{ContentType: "audio/webm", Audio: strings.NewReader(strings.Repeat("a", models.MaxMessageBytes+1))}, want: ErrVoicemailTooLarge},
		{name: "declared too long", up: VoicemailUpload{ContentType: "audio/webm", Duration: maxLen + voicemailDurationSlack + time.Second, Audio: strings.NewReader("x")}, want: ErrVoicemailTooLong},
		{name: "negative duration", up: VoicemailUpload{ContentType: "audio/webm", Duration: -time.Second, Audio: strings.NewReader("x")}, want: ErrVoicemailTooLong},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newVoicemailRig()
			offer := rig.mint(t, callee, caller, "m-caller")

			if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, tc.up); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if rig.messages.count(callee) != 0 || rig.storage.savedCount() != 0 {
				t.Fatalf("rejected upload wrote: messages=%d saved=%d", rig.messages.count(callee), rig.storage.savedCount())
			}
			// The token was not spent: a valid upload (at the size limit, with
			// a declared length within the slack) still succeeds.
			ok := VoicemailUpload{
				ContentType: "audio/ogg",
				Duration:    maxLen + voicemailDurationSlack,
				Audio:       strings.NewReader(strings.Repeat("b", models.MaxMessageBytes)),
			}
			if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, ok); err != nil {
				t.Fatalf("valid upload after rejection: %v", err)
			}
			if n := rig.messages.count(callee); n != 1 {
				t.Fatalf("callee inbox = %d, want 1", n)
			}
		})
	}
}

// TestVoicemailFailedSaveCanRetry: a storage or store failure leaves the token
// usable, so the browser's retry writes the one message.
func TestVoicemailFailedSaveCanRetry(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	ctx := context.Background()

	t.Run("storage", func(t *testing.T) {
		rig := newVoicemailRig()
		offer := rig.mint(t, callee, caller, "m-caller")
		rig.storage.saveErr = errors.New("disk full")
		if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("m")); err == nil {
			t.Fatalf("upload with failing storage succeeded")
		}
		rig.storage.saveErr = nil
		if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("m")); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if n := rig.messages.count(callee); n != 1 {
			t.Fatalf("callee inbox = %d, want 1", n)
		}
	})
	t.Run("message store", func(t *testing.T) {
		rig := newVoicemailRig()
		offer := rig.mint(t, callee, caller, "m-caller")
		rig.messages.addErr = errors.New("db down")
		if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("m")); err == nil {
			t.Fatalf("upload with failing store succeeded")
		}
		rig.messages.addErr = nil
		if _, err := rig.svc.LeaveVoicemail(ctx, offer.Token, clip("m")); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if n := rig.messages.count(callee); n != 1 {
			t.Fatalf("callee inbox = %d, want 1", n)
		}
	})
}

// TestVoicemailConcurrentUploadsWriteOnce: many simultaneous uploads with one
// token produce exactly one message; the others are rejected.
func TestVoicemailConcurrentUploadsWriteOnce(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	ctx := context.Background()
	rig := newVoicemailRig()
	offer := rig.mint(t, callee, caller, "m-caller")

	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = rig.svc.LeaveVoicemail(ctx, offer.Token, clip("m"))
		}(i)
	}
	close(start)
	wg.Wait()

	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrVoicemailGone), errors.Is(err, ErrVoicemailInProgress):
		default:
			t.Fatalf("unexpected upload error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("successful uploads = %d, want 1", ok)
	}
	if c := rig.messages.count(callee); c != 1 {
		t.Fatalf("callee inbox = %d, want 1", c)
	}
}

// voicemailCallRig wires the real machine service into a call service as its
// MachineRouter, over the sweep rig's fakes (mutable presence, manual timers,
// injected sweep clock).
func newVoicemailCallRig(t *testing.T, present map[models.HomeNumber][]models.Member) (*sweepRig, *voicemailRig) {
	t.Helper()
	calls := newSweepRig(t, present)
	vm := newVoicemailRig()
	calls.svc.SetMachineRouter(vm.svc)
	return calls, vm
}

// TestVoicemailThroughRingOut drives the call flow with the real machine: the
// ring-out delivers MACHINE_ANSWERED with a live token to the dialing member;
// the caller hangs up (back to Idle, no message yet) and the browser's upload
// right after hangup writes the one message.
func TestVoicemailThroughRingOut(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	callerM := models.Member{ID: "m-caller", Home: caller, Name: "Ann"}
	ctx := context.Background()

	calls, vm := newVoicemailCallRig(t, map[models.HomeNumber][]models.Member{caller: {callerM}})
	calls.seedHomes(caller, callee)
	if _, err := calls.svc.Dial(ctx, caller, callerM.ID, callee); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	calls.onlyTimer(t).fire()

	answers := calls.bcast.machineAnswers()
	if len(answers) != 1 {
		t.Fatalf("MACHINE_ANSWERED deliveries = %d, want 1", len(answers))
	}
	a := answers[0]
	if a.callerHome != caller || a.callerMember != callerM.ID || a.offer.CalleeHome != callee || a.offer.HasGreeting {
		t.Fatalf("MACHINE_ANSWERED = %+v", a)
	}
	calls.wantState(t, callee, models.StateIdle)
	calls.wantState(t, caller, models.StateDialing)

	if _, err := calls.svc.Hangup(ctx, caller, callerM.ID); err != nil {
		t.Fatalf("Hangup: %v", err)
	}
	calls.wantState(t, caller, models.StateIdle)
	if n := vm.messages.count(callee); n != 0 {
		t.Fatalf("hangup wrote %d messages, want 0", n)
	}

	if _, err := vm.svc.LeaveVoicemail(ctx, a.offer.Token, clip("after-hangup")); err != nil {
		t.Fatalf("upload after hangup: %v", err)
	}
	if n := vm.messages.count(callee); n != 1 {
		t.Fatalf("callee inbox = %d, want 1", n)
	}
	if waiting, ok := vm.bcast.lastWaiting(callee); !ok || !waiting {
		t.Fatalf("message-waiting = %v (pushed=%v), want true", waiting, ok)
	}
}

// TestVoicemailAbandonedRecording: the caller never uploads (tab closed, or a
// hangup with nothing sent). Whether it ends by hangup or by the liveness
// sweep, both lines end Idle with no machine bookkeeping left, no message is
// written, and the token later expires unused.
func TestVoicemailAbandonedRecording(t *testing.T) {
	const caller = models.HomeNumber(10001)
	const callee = models.HomeNumber(10002)
	callerM := models.Member{ID: "m-caller", Home: caller, Name: "Ann"}

	for _, how := range []string{"hangup", "sweep"} {
		t.Run(how, func(t *testing.T) {
			ctx := context.Background()
			calls, vm := newVoicemailCallRig(t, map[models.HomeNumber][]models.Member{caller: {callerM}})
			calls.seedHomes(caller, callee)
			if _, err := calls.svc.Dial(ctx, caller, callerM.ID, callee); err != nil {
				t.Fatalf("Dial: %v", err)
			}
			calls.onlyTimer(t).fire()
			answers := calls.bcast.machineAnswers()
			if len(answers) != 1 {
				t.Fatalf("MACHINE_ANSWERED deliveries = %d, want 1", len(answers))
			}
			token := answers[0].offer.Token

			switch how {
			case "hangup":
				if _, err := calls.svc.Hangup(ctx, caller, callerM.ID); err != nil {
					t.Fatalf("Hangup: %v", err)
				}
			case "sweep":
				calls.presence.setHome(caller, nil) // the tab closed
				calls.sweep(t)
			}

			calls.wantEnded(t, caller)
			calls.wantState(t, callee, models.StateIdle)
			calls.svc.mu.Lock()
			_, active := calls.svc.machineActive[caller]
			_, dialing := calls.svc.dialingMembers[caller]
			calls.svc.mu.Unlock()
			if active || dialing {
				t.Fatalf("machineActive=%v dialingMember=%v after abandonment, want both cleared", active, dialing)
			}
			if vm.messages.count(callee) != 0 || vm.storage.savedCount() != 0 {
				t.Fatalf("abandoned recording wrote: messages=%d saved=%d", vm.messages.count(callee), vm.storage.savedCount())
			}

			// The token expires unused; a late upload writes nothing.
			vm.advance(VoicemailTokenTTL)
			if _, err := vm.svc.LeaveVoicemail(ctx, token, clip("too-late")); !errors.Is(err, ErrVoicemailGone) {
				t.Fatalf("late upload err = %v, want ErrVoicemailGone", err)
			}
			if n := vm.messages.count(callee); n != 0 {
				t.Fatalf("callee inbox = %d after expiry, want 0", n)
			}

			// The caller's line is free for a new call.
			if _, err := calls.svc.Dial(ctx, caller, callerM.ID, callee); err != nil {
				t.Fatalf("redial after abandonment: %v", err)
			}
		})
	}
}
