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

// fakeSessionStore is an in-memory store.SessionStore that mirrors the Postgres
// semantics the design relies on: conn_id is the unique key (upsert refreshes a
// row rather than duplicating it), presence is "a session with a heartbeat at
// or after the cutoff", and reaping deletes stale rows and returns them. It
// uses an injected clock so heartbeat ages are deterministic without sleeping.
type fakeSessionStore struct {
	mu       sync.Mutex
	byConn   map[string]*models.Session
	members  map[models.MemberID]models.Member // id -> member (for the present-set join)
	now      func() time.Time
	nextID   int
	touchErr error
}

func newFakeSessionStore(now func() time.Time) *fakeSessionStore {
	return &fakeSessionStore{
		byConn:  map[string]*models.Session{},
		members: map[models.MemberID]models.Member{},
		now:     now,
	}
}

// seedMember registers a member so the present-set join can resolve its name.
func (f *fakeSessionStore) seedMember(m models.Member) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.members[m.ID] = m
}

// ListMembers returns the seeded members of home, so Join can check that a
// member id belongs to the home it joins.
func (f *fakeSessionStore) ListMembers(_ context.Context, home models.HomeNumber) ([]models.Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ms []models.Member
	for _, m := range f.members {
		if m.Home == home {
			ms = append(ms, m)
		}
	}
	return ms, nil
}

func (f *fakeSessionStore) UpsertSession(_ context.Context, home models.HomeNumber, member models.MemberID, conn string) (models.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if s, ok := f.byConn[conn]; ok {
		s.Home = home
		s.Member = member
		s.LastHeartbeatAt = now
		return *s, nil
	}
	f.nextID++
	s := &models.Session{
		ID:              string(rune(f.nextID)),
		Member:          member,
		Home:            home,
		ConnID:          conn,
		ConnectedAt:     now,
		LastHeartbeatAt: now,
	}
	f.byConn[conn] = s
	return *s, nil
}

func (f *fakeSessionStore) TouchSession(_ context.Context, conn string) (models.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.touchErr != nil {
		return models.Session{}, f.touchErr
	}
	s, ok := f.byConn[conn]
	if !ok {
		return models.Session{}, store.ErrNotFound
	}
	s.LastHeartbeatAt = f.now()
	return *s, nil
}

func (f *fakeSessionStore) DeleteSession(_ context.Context, conn string) (models.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.byConn[conn]
	if !ok {
		return models.Session{}, store.ErrNotFound
	}
	delete(f.byConn, conn)
	return *s, nil
}

func (f *fakeSessionStore) ReapStaleSessions(_ context.Context, cutoff time.Time) ([]models.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var reaped []models.Session
	for conn, s := range f.byConn {
		if s.LastHeartbeatAt.Before(cutoff) {
			reaped = append(reaped, *s)
			delete(f.byConn, conn)
		}
	}
	return reaped, nil
}

func (f *fakeSessionStore) ListPresentMembers(_ context.Context, home models.HomeNumber, cutoff time.Time) ([]models.Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[models.MemberID]bool{}
	var members []models.Member
	for _, s := range f.byConn {
		if s.Home != home {
			continue
		}
		if s.LastHeartbeatAt.Before(cutoff) {
			continue
		}
		if seen[s.Member] {
			continue
		}
		seen[s.Member] = true
		m, ok := f.members[s.Member]
		if !ok {
			m = models.Member{ID: s.Member, Home: home}
		}
		members = append(members, m)
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
	return members, nil
}

// recordingBroadcaster captures every BroadcastWhosHome call so tests can
// assert what was pushed and to which home. It is safe for concurrent use so
// the reaper's goroutine-free direct calls and any future concurrency are fine.
type recordingBroadcaster struct {
	mu    sync.Mutex
	calls []broadcastCall
}

type broadcastCall struct {
	home    models.HomeNumber
	members []models.Member
}

func (r *recordingBroadcaster) BroadcastWhosHome(home models.HomeNumber, members []models.Member) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, broadcastCall{home: home, members: members})
}

func (r *recordingBroadcaster) lastFor(home models.HomeNumber) (broadcastCall, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.calls) - 1; i >= 0; i-- {
		if r.calls[i].home == home {
			return r.calls[i], true
		}
	}
	return broadcastCall{}, false
}

func (r *recordingBroadcaster) countFor(home models.HomeNumber) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c.home == home {
			n++
		}
	}
	return n
}

func memberNames(ms []models.Member) []string {
	names := make([]string, 0, len(ms))
	for _, m := range ms {
		names = append(names, m.Name)
	}
	sort.Strings(names)
	return names
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestPresenceJoinMarksPresentAndBroadcasts asserts Join upserts a session,
// makes the member present, and broadcasts the updated "who's home" set
// (Req 5.1, 5.4).
func TestPresenceJoinMarksPresentAndBroadcasts(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	fs := newFakeSessionStore(func() time.Time { return now })
	alice := models.Member{ID: "m-alice", Home: 10001, Name: "Alice"}
	fs.seedMember(alice)
	bc := &recordingBroadcaster{}
	svc := newPresenceService(fs, withClock(func() time.Time { return now }), WithPresenceBroadcaster(bc), WithPresenceTimeout(30*time.Second))

	if err := svc.Join(context.Background(), 10001, alice.ID, "conn-1"); err != nil {
		t.Fatalf("Join: %v", err)
	}

	present, err := svc.WhosHome(context.Background(), 10001)
	if err != nil {
		t.Fatalf("WhosHome: %v", err)
	}
	if got := memberNames(present); !equalStrings(got, []string{"Alice"}) {
		t.Fatalf("present = %v, want [Alice]", got)
	}
	call, ok := bc.lastFor(10001)
	if !ok {
		t.Fatalf("no WHOS_HOME broadcast for home 10001")
	}
	if got := memberNames(call.members); !equalStrings(got, []string{"Alice"}) {
		t.Fatalf("broadcast members = %v, want [Alice]", got)
	}
}

// TestPresenceJoinRefusesMemberOfAnotherHome asserts a session for one home
// cannot mark a member of a different home present (task 25.1, Req 5.1,
// PR-4): Join fails, no presence row is written, and the member shows up in
// neither home's "who's home". Unknown member ids are refused the same way.
func TestPresenceJoinRefusesMemberOfAnotherHome(t *testing.T) {
	tests := []struct {
		name   string
		member models.MemberID
	}{
		{name: "member of another home", member: "m-alice"},
		{name: "unknown member id", member: "m-nobody"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Unix(1_700_000_000, 0)
			fs := newFakeSessionStore(func() time.Time { return now })
			fs.seedMember(models.Member{ID: "m-alice", Home: 10001, Name: "Alice"})
			svc := newPresenceService(fs, withClock(func() time.Time { return now }), WithPresenceTimeout(30*time.Second))
			ctx := context.Background()

			err := svc.Join(ctx, 10002, tt.member, "conn-x")
			if err == nil {
				t.Fatal("Join with a member outside the home succeeded, want an error")
			}
			if !errors.Is(err, ErrMemberNotInHome) {
				t.Fatalf("Join err = %v, want ErrMemberNotInHome", err)
			}
			if n := len(fs.byConn); n != 0 {
				t.Fatalf("presence rows = %d, want 0", n)
			}
			for _, home := range []models.HomeNumber{10001, 10002} {
				present, err := svc.WhosHome(ctx, home)
				if err != nil {
					t.Fatalf("WhosHome(%d): %v", home, err)
				}
				if len(present) != 0 {
					t.Fatalf("home %d present = %v, want none", home, memberNames(present))
				}
			}
		})
	}
}

// TestPresenceHeartbeatKeepsMemberPresent asserts a heartbeat refreshes the
// session so a member stays present past what would otherwise be the timeout,
// and that a heartbeat for an unknown connection is reported as not-found
// (Req 5.2).
func TestPresenceHeartbeatKeepsMemberPresent(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	fs := newFakeSessionStore(clock)
	bob := models.Member{ID: "m-bob", Home: 10002, Name: "Bob"}
	fs.seedMember(bob)
	svc := newPresenceService(fs, withClock(clock), WithPresenceTimeout(30*time.Second))

	if err := svc.Join(context.Background(), 10002, bob.ID, "conn-b"); err != nil {
		t.Fatalf("Join: %v", err)
	}

	// Advance almost to the timeout, then heartbeat to refresh.
	now = now.Add(25 * time.Second)
	if err := svc.Heartbeat(context.Background(), "conn-b"); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	// Advance another 25s: without the heartbeat Bob would be stale (50s > 30s),
	// but the heartbeat reset the age to 25s so he is still present.
	now = now.Add(25 * time.Second)
	present, err := svc.WhosHome(context.Background(), 10002)
	if err != nil {
		t.Fatalf("WhosHome: %v", err)
	}
	if got := memberNames(present); !equalStrings(got, []string{"Bob"}) {
		t.Fatalf("present = %v, want [Bob] (heartbeat should keep him present)", got)
	}

	// A heartbeat for a connection with no session is a not-found signal.
	if err := svc.Heartbeat(context.Background(), "conn-unknown"); err != store.ErrNotFound {
		t.Fatalf("Heartbeat(unknown) err = %v, want ErrNotFound", err)
	}
}

// TestPresenceLeaveMarksAbsentAndBroadcasts asserts Leave deletes the session,
// drops the member from "who's home", and rebroadcasts the (now smaller) set
// (Req 5.3, 5.4).
func TestPresenceLeaveMarksAbsentAndBroadcasts(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	fs := newFakeSessionStore(clock)
	alice := models.Member{ID: "m-alice", Home: 10001, Name: "Alice"}
	bob := models.Member{ID: "m-bob", Home: 10001, Name: "Bob"}
	fs.seedMember(alice)
	fs.seedMember(bob)
	bc := &recordingBroadcaster{}
	svc := newPresenceService(fs, withClock(clock), WithPresenceBroadcaster(bc), WithPresenceTimeout(30*time.Second))

	_ = svc.Join(context.Background(), 10001, alice.ID, "conn-a")
	_ = svc.Join(context.Background(), 10001, bob.ID, "conn-b")

	if err := svc.Leave(context.Background(), "conn-a"); err != nil {
		t.Fatalf("Leave: %v", err)
	}

	present, _ := svc.WhosHome(context.Background(), 10001)
	if got := memberNames(present); !equalStrings(got, []string{"Bob"}) {
		t.Fatalf("after leave present = %v, want [Bob]", got)
	}
	call, ok := bc.lastFor(10001)
	if !ok {
		t.Fatalf("no broadcast after leave")
	}
	if got := memberNames(call.members); !equalStrings(got, []string{"Bob"}) {
		t.Fatalf("last broadcast members = %v, want [Bob]", got)
	}

	// Leaving an already-gone connection is a no-op (no error, no extra
	// broadcast).
	before := bc.countFor(10001)
	if err := svc.Leave(context.Background(), "conn-a"); err != nil {
		t.Fatalf("Leave(gone) err = %v, want nil", err)
	}
	if after := bc.countFor(10001); after != before {
		t.Fatalf("Leave(gone) broadcast count = %d, want unchanged %d", after, before)
	}
}

// TestPresenceLeaveInvokesHangupHook asserts the disconnect-is-a-hangup seam
// fires with the leaving session's (home, member) so the call layer can treat a
// drop as a hangup. The hook is optional; this proves it is wired when present.
func TestPresenceLeaveInvokesHangupHook(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	fs := newFakeSessionStore(clock)
	alice := models.Member{ID: "m-alice", Home: 10001, Name: "Alice"}
	fs.seedMember(alice)

	var (
		gotHome   models.HomeNumber
		gotMember models.MemberID
		called    int
	)
	hook := func(_ context.Context, home models.HomeNumber, member models.MemberID) {
		called++
		gotHome, gotMember = home, member
	}
	svc := newPresenceService(fs, withClock(clock), WithHangupHook(hook), WithPresenceTimeout(30*time.Second))

	_ = svc.Join(context.Background(), 10001, alice.ID, "conn-a")
	if err := svc.Leave(context.Background(), "conn-a"); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	if called != 1 {
		t.Fatalf("hangup hook called %d times, want 1", called)
	}
	if gotHome != 10001 || gotMember != alice.ID {
		t.Fatalf("hook got (%d, %s), want (10001, %s)", gotHome, gotMember, alice.ID)
	}
}

// TestPresenceReapInvokesHangupHookPerSession asserts a timed-out session is a
// disconnect (PR-E6): the reaper hands EVERY reaped session's (home, member) to
// the hangup hook, across homes and including several sessions of one home,
// and never calls it for a session that is still fresh.
func TestPresenceReapInvokesHangupHookPerSession(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	fs := newFakeSessionStore(clock)

	type hangup struct {
		home   models.HomeNumber
		member models.MemberID
	}
	var mu sync.Mutex
	got := map[hangup]int{}
	hook := func(_ context.Context, home models.HomeNumber, member models.MemberID) {
		mu.Lock()
		defer mu.Unlock()
		got[hangup{home, member}]++
	}
	for _, m := range []models.Member{
		{ID: "m-a1", Home: 10001}, {ID: "m-a2", Home: 10001},
		{ID: "m-b1", Home: 10002}, {ID: "m-fresh", Home: 10002},
	} {
		fs.seedMember(m)
	}
	svc := newPresenceService(fs, withClock(clock), WithPresenceTimeout(30*time.Second))
	svc.SetHangupHook(hook)

	ctx := context.Background()
	_ = svc.Join(ctx, 10001, "m-a1", "conn-a1")
	_ = svc.Join(ctx, 10001, "m-a2", "conn-a2")
	_ = svc.Join(ctx, 10002, "m-b1", "conn-b1")
	now = now.Add(40 * time.Second)
	_ = svc.Join(ctx, 10002, "m-fresh", "conn-fresh")

	if _, err := svc.Reap(ctx); err != nil {
		t.Fatalf("Reap: %v", err)
	}

	want := map[hangup]int{
		{10001, "m-a1"}: 1,
		{10001, "m-a2"}: 1,
		{10002, "m-b1"}: 1,
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != len(want) {
		t.Fatalf("hook calls = %v, want %v", got, want)
	}
	for k, n := range want {
		if got[k] != n {
			t.Fatalf("hook calls = %v, want %v", got, want)
		}
	}
}

// TestPresenceReaperDropsTimedOutSessions asserts the reaper deletes sessions
// whose heartbeat aged past the timeout, removes them from "who's home", and
// rebroadcasts each affected home exactly once — while leaving fresh sessions
// present (Req 5.2, 5.3, 5.4).
func TestPresenceReaperDropsTimedOutSessions(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	now := start
	clock := func() time.Time { return now }
	fs := newFakeSessionStore(clock)
	stale := models.Member{ID: "m-stale", Home: 10001, Name: "Stale"}
	fresh := models.Member{ID: "m-fresh", Home: 10001, Name: "Fresh"}
	fs.seedMember(stale)
	fs.seedMember(fresh)
	bc := &recordingBroadcaster{}
	svc := newPresenceService(fs, withClock(clock), WithPresenceBroadcaster(bc), WithPresenceTimeout(30*time.Second))

	// Stale joins now; Fresh joins 40s later.
	_ = svc.Join(context.Background(), 10001, stale.ID, "conn-stale")
	now = now.Add(40 * time.Second)
	_ = svc.Join(context.Background(), 10001, fresh.ID, "conn-fresh")

	countBeforeReap := bc.countFor(10001)

	// Reap at now: Stale's heartbeat is 40s old (> 30s) and is dropped; Fresh's
	// is current and survives.
	affected, err := svc.Reap(context.Background())
	if err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if len(affected) != 1 || affected[0] != 10001 {
		t.Fatalf("affected = %v, want [10001]", affected)
	}

	present, _ := svc.WhosHome(context.Background(), 10001)
	if got := memberNames(present); !equalStrings(got, []string{"Fresh"}) {
		t.Fatalf("after reap present = %v, want [Fresh]", got)
	}
	// Exactly one rebroadcast for the affected home during the reap.
	if got := bc.countFor(10001) - countBeforeReap; got != 1 {
		t.Fatalf("reap broadcasts for home 10001 = %d, want 1", got)
	}
	call, _ := bc.lastFor(10001)
	if got := memberNames(call.members); !equalStrings(got, []string{"Fresh"}) {
		t.Fatalf("reap broadcast members = %v, want [Fresh]", got)
	}
}

// TestPresenceScopedPerHome asserts presence and broadcasts never leak across
// homes: a member joining home A never appears in home B's present set, and a
// broadcast for A is never delivered as B's (Req 5.4; design invariant that
// everything is scoped per home).
func TestPresenceScopedPerHome(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	fs := newFakeSessionStore(clock)
	aliceA := models.Member{ID: "m-alice", Home: 10001, Name: "Alice"}
	bobB := models.Member{ID: "m-bob", Home: 10002, Name: "Bob"}
	fs.seedMember(aliceA)
	fs.seedMember(bobB)
	bc := &recordingBroadcaster{}
	svc := newPresenceService(fs, withClock(clock), WithPresenceBroadcaster(bc), WithPresenceTimeout(30*time.Second))

	_ = svc.Join(context.Background(), 10001, aliceA.ID, "conn-a")
	_ = svc.Join(context.Background(), 10002, bobB.ID, "conn-b")

	homeA, _ := svc.WhosHome(context.Background(), 10001)
	homeB, _ := svc.WhosHome(context.Background(), 10002)
	if got := memberNames(homeA); !equalStrings(got, []string{"Alice"}) {
		t.Fatalf("home 10001 present = %v, want [Alice]", got)
	}
	if got := memberNames(homeB); !equalStrings(got, []string{"Bob"}) {
		t.Fatalf("home 10002 present = %v, want [Bob]", got)
	}

	// Each broadcast is scoped to its own home's roster.
	callA, _ := bc.lastFor(10001)
	if got := memberNames(callA.members); !equalStrings(got, []string{"Alice"}) {
		t.Fatalf("home 10001 broadcast = %v, want [Alice]", got)
	}
	callB, _ := bc.lastFor(10002)
	if got := memberNames(callB.members); !equalStrings(got, []string{"Bob"}) {
		t.Fatalf("home 10002 broadcast = %v, want [Bob]", got)
	}
}

// TestPresenceReaperCollapsesPerHome asserts that when several sessions of the
// same home time out together, the reaper rebroadcasts that home only once.
func TestPresenceReaperCollapsesPerHome(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	now := start
	clock := func() time.Time { return now }
	fs := newFakeSessionStore(clock)
	for _, m := range []models.Member{
		{ID: "m-1", Home: 10001, Name: "One"},
		{ID: "m-2", Home: 10001, Name: "Two"},
	} {
		fs.seedMember(m)
	}
	bc := &recordingBroadcaster{}
	svc := newPresenceService(fs, withClock(clock), WithPresenceBroadcaster(bc), WithPresenceTimeout(30*time.Second))

	_ = svc.Join(context.Background(), 10001, "m-1", "conn-1")
	_ = svc.Join(context.Background(), 10001, "m-2", "conn-2")
	countBefore := bc.countFor(10001)

	// Both age out together.
	now = now.Add(40 * time.Second)
	affected, err := svc.Reap(context.Background())
	if err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if len(affected) != 1 || affected[0] != 10001 {
		t.Fatalf("affected = %v, want exactly [10001]", affected)
	}
	if got := bc.countFor(10001) - countBefore; got != 1 {
		t.Fatalf("reap rebroadcasts = %d, want 1 (collapsed per home)", got)
	}
}

// --- Table-driven present-iff-live-session sequences (design Property 5) ------
//
// The tests above each pin one scenario per function. This block is the task's
// core deliverable: a single table of scripted connect/heartbeat/disconnect/
// timeout SEQUENCES, each driving the service step by step and asserting the
// design's Property 5 invariant —
//
//	member present(h) ⟺ ∃ a live connection for that member with a recent heartbeat
//
// — via per-home checkpoints. Steps run against a controllable clock so timeouts
// are deterministic without sleeping, and rows mix multiple homes so the table
// also proves presence and broadcasts never leak across homes (Req 5.4).

// seat binds a connection to a (home, member, name) so a step can refer to a
// connection by its conn id and the table can resolve the member for seeding.
type seat struct {
	conn   string
	home   models.HomeNumber
	member models.MemberID
	name   string
}

// presenceStep is one scripted action in a sequence. Exactly one of the action
// fields is meaningful per step (chosen by kind); check carries an assertion
// evaluated after the action runs.
type presenceStep struct {
	kind    string        // "join", "heartbeat", "leave", "advance", "reap"
	conn    string        // join/heartbeat/leave target
	advance time.Duration // advance: how far the clock moves
	check   map[models.HomeNumber][]string
}

// TestPresenceSequencesPresentIffLiveSession runs scripted lifecycles and, at
// each checkpoint, asserts a member is present in a home iff that member still
// has a live connection whose heartbeat is within the timeout window — the
// Property 5 invariant (Req 5.1 connect, 5.2 heartbeat/timeout, 5.3 disconnect/
// timeout, 5.4 per-home scoping of the present set and its broadcast).
func TestPresenceSequencesPresentIffLiveSession(t *testing.T) {
	const timeout = 30 * time.Second

	tests := []struct {
		name  string
		seats []seat
		steps []presenceStep
	}{
		{
			// 5.1: a connect makes the member present immediately.
			name:  "connect marks present",
			seats: []seat{{conn: "c1", home: 10001, member: "m-alice", name: "Alice"}},
			steps: []presenceStep{
				{kind: "join", conn: "c1", check: map[models.HomeNumber][]string{10001: {"Alice"}}},
			},
		},
		{
			// 5.2: with no heartbeat the session ages past the timeout and the
			// reaper drops it, so the member becomes absent.
			name:  "no heartbeat then timeout reaps to absent",
			seats: []seat{{conn: "c1", home: 10001, member: "m-alice", name: "Alice"}},
			steps: []presenceStep{
				{kind: "join", conn: "c1", check: map[models.HomeNumber][]string{10001: {"Alice"}}},
				{kind: "advance", advance: 31 * time.Second},
				{kind: "reap", check: map[models.HomeNumber][]string{10001: {}}},
			},
		},
		{
			// 5.2: a heartbeat before the window elapses refreshes the session,
			// so the member stays present across what would have been a timeout.
			name:  "heartbeat keeps present past original window",
			seats: []seat{{conn: "c1", home: 10001, member: "m-alice", name: "Alice"}},
			steps: []presenceStep{
				{kind: "join", conn: "c1"},
				{kind: "advance", advance: 25 * time.Second},
				{kind: "heartbeat", conn: "c1"},
				{kind: "advance", advance: 25 * time.Second}, // 50s since join, 25s since beat
				{kind: "reap", check: map[models.HomeNumber][]string{10001: {"Alice"}}},
			},
		},
		{
			// 5.3: an explicit disconnect (Leave) marks the member absent at once,
			// before any timeout.
			name:  "disconnect marks absent immediately",
			seats: []seat{{conn: "c1", home: 10001, member: "m-alice", name: "Alice"}},
			steps: []presenceStep{
				{kind: "join", conn: "c1", check: map[models.HomeNumber][]string{10001: {"Alice"}}},
				{kind: "leave", conn: "c1", check: map[models.HomeNumber][]string{10001: {}}},
			},
		},
		{
			// 5.1/5.2/5.3 end to end: reconnecting after a disconnect restores
			// presence, and a later heartbeat keeps it; the reaper is a no-op.
			name:  "rejoin after disconnect restores presence",
			seats: []seat{{conn: "c1", home: 10001, member: "m-alice", name: "Alice"}},
			steps: []presenceStep{
				{kind: "join", conn: "c1"},
				{kind: "leave", conn: "c1", check: map[models.HomeNumber][]string{10001: {}}},
				{kind: "join", conn: "c1", check: map[models.HomeNumber][]string{10001: {"Alice"}}},
				{kind: "advance", advance: 10 * time.Second},
				{kind: "heartbeat", conn: "c1"},
				{kind: "advance", advance: 25 * time.Second},
				{kind: "reap", check: map[models.HomeNumber][]string{10001: {"Alice"}}},
			},
		},
		{
			// 5.2: in a mixed home one member keeps beating while another goes
			// quiet; a single reap drops only the stale one.
			name: "reaper drops only the stale member of a home",
			seats: []seat{
				{conn: "c-fresh", home: 10001, member: "m-fresh", name: "Fresh"},
				{conn: "c-stale", home: 10001, member: "m-stale", name: "Stale"},
			},
			steps: []presenceStep{
				{kind: "join", conn: "c-fresh"},
				{kind: "join", conn: "c-stale", check: map[models.HomeNumber][]string{10001: {"Fresh", "Stale"}}},
				{kind: "advance", advance: 20 * time.Second},
				{kind: "heartbeat", conn: "c-fresh"},         // only Fresh beats
				{kind: "advance", advance: 20 * time.Second}, // Stale now 40s old, Fresh 20s
				{kind: "reap", check: map[models.HomeNumber][]string{10001: {"Fresh"}}},
			},
		},
		{
			// 5.4: two homes run concurrently; presence in one never appears in
			// the other, and reaping one home does not disturb the other.
			name: "presence is scoped per home across a sequence",
			seats: []seat{
				{conn: "a1", home: 10001, member: "m-alice", name: "Alice"},
				{conn: "b1", home: 10002, member: "m-bob", name: "Bob"},
			},
			steps: []presenceStep{
				{kind: "join", conn: "a1"},
				{kind: "join", conn: "b1", check: map[models.HomeNumber][]string{
					10001: {"Alice"},
					10002: {"Bob"},
				}},
				// Alice goes quiet; Bob keeps beating.
				{kind: "advance", advance: 20 * time.Second},
				{kind: "heartbeat", conn: "b1"},
				{kind: "advance", advance: 20 * time.Second}, // Alice 40s old, Bob 20s
				{kind: "reap", check: map[models.HomeNumber][]string{
					10001: {},      // Alice reaped out of home 10001 only
					10002: {"Bob"}, // home 10002 untouched
				}},
				// Bob disconnects; home 10001 stays empty, home 10002 empties too.
				{kind: "leave", conn: "b1", check: map[models.HomeNumber][]string{
					10001: {},
					10002: {},
				}},
			},
		},
		{
			// 5.4: multiple homes each with multiple members, interleaved, with a
			// checkpoint confirming each home's roster is exactly its own members.
			name: "two full homes stay independent",
			seats: []seat{
				{conn: "a1", home: 10001, member: "m-a1", name: "Ann"},
				{conn: "a2", home: 10001, member: "m-a2", name: "Amy"},
				{conn: "b1", home: 10002, member: "m-b1", name: "Ben"},
				{conn: "b2", home: 10002, member: "m-b2", name: "Bea"},
			},
			steps: []presenceStep{
				{kind: "join", conn: "a1"},
				{kind: "join", conn: "b1"},
				{kind: "join", conn: "a2"},
				{kind: "join", conn: "b2", check: map[models.HomeNumber][]string{
					10001: {"Amy", "Ann"},
					10002: {"Bea", "Ben"},
				}},
				// One member of each home drops; the rosters shrink independently.
				{kind: "leave", conn: "a1"},
				{kind: "leave", conn: "b2", check: map[models.HomeNumber][]string{
					10001: {"Amy"},
					10002: {"Ben"},
				}},
			},
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1_700_000_000, 0)
			clock := func() time.Time { return now }
			fs := newFakeSessionStore(clock)

			// Resolve each seat's member and index the connection -> (home,
			// member) binding so Join steps carry the right arguments.
			bind := map[string]seat{}
			for _, s := range tc.seats {
				fs.seedMember(models.Member{ID: s.member, Home: s.home, Name: s.name})
				bind[s.conn] = s
			}

			bc := &recordingBroadcaster{}
			svc := newPresenceService(fs,
				withClock(clock),
				WithPresenceBroadcaster(bc),
				WithPresenceTimeout(timeout),
			)
			ctx := context.Background()

			for i, step := range tc.steps {
				switch step.kind {
				case "join":
					s := bind[step.conn]
					if err := svc.Join(ctx, s.home, s.member, ConnID(step.conn)); err != nil {
						t.Fatalf("step %d join(%s): %v", i, step.conn, err)
					}
				case "heartbeat":
					if err := svc.Heartbeat(ctx, ConnID(step.conn)); err != nil {
						t.Fatalf("step %d heartbeat(%s): %v", i, step.conn, err)
					}
				case "leave":
					if err := svc.Leave(ctx, ConnID(step.conn)); err != nil {
						t.Fatalf("step %d leave(%s): %v", i, step.conn, err)
					}
				case "advance":
					now = now.Add(step.advance)
				case "reap":
					if _, err := svc.Reap(ctx); err != nil {
						t.Fatalf("step %d reap: %v", i, err)
					}
				default:
					t.Fatalf("step %d: unknown kind %q", i, step.kind)
				}

				// Assert the present-iff-live-session invariant at this
				// checkpoint for every home named in the step.
				for home, want := range step.check {
					present, err := svc.WhosHome(ctx, home)
					if err != nil {
						t.Fatalf("step %d WhosHome(%d): %v", i, home, err)
					}
					got := memberNames(present)
					sort.Strings(want)
					if !equalStrings(got, want) {
						t.Fatalf("step %d: home %d present = %v, want %v", i, home, got, want)
					}
				}
			}
		})
	}
}
