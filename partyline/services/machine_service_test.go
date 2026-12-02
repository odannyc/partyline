package services

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// inMemoryGreetingStore is a stateful stand-in for store.GreetingStore that
// mirrors the Postgres backing's one-greeting-per-home contract: SaveGreeting
// upserts keyed by home_number, so a second save for the same home REPLACES the
// first rather than accumulating. It hands out sequential ids so a replace is
// observable (the id changes) and scopes reads by home.
type inMemoryGreetingStore struct {
	mu        sync.Mutex
	nextID    int
	greetings map[models.HomeNumber]models.Greeting
}

func newInMemoryGreetingStore() *inMemoryGreetingStore {
	return &inMemoryGreetingStore{greetings: map[models.HomeNumber]models.Greeting{}}
}

func (g *inMemoryGreetingStore) SaveGreeting(_ context.Context, in models.Greeting) (models.Greeting, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID++
	saved := models.Greeting{
		ID:          "greeting-" + itoa(g.nextID),
		Home:        in.Home,
		StoragePath: in.StoragePath,
		ContentType: in.ContentType,
	}
	g.greetings[in.Home] = saved // keyed by home -> replaces the previous
	return saved, nil
}

func (g *inMemoryGreetingStore) GetGreeting(_ context.Context, home models.HomeNumber) (models.Greeting, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	saved, ok := g.greetings[home]
	if !ok {
		return models.Greeting{}, store.ErrNotFound
	}
	return saved, nil
}

func (g *inMemoryGreetingStore) DeleteGreeting(_ context.Context, home models.HomeNumber) (models.Greeting, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	saved, ok := g.greetings[home]
	if !ok {
		return models.Greeting{}, store.ErrNotFound
	}
	delete(g.greetings, home)
	return saved, nil
}

// count reports how many greetings a home holds; used to assert a replace never
// leaves two rows behind.
func (g *inMemoryGreetingStore) count(home models.HomeNumber) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.greetings[home]; ok {
		return 1
	}
	return 0
}

// fakeGreetingStorage is a stand-in for the storage volume: it records what was
// written (bytes + content type) and hands back a unique path per call so a new
// greeting never reuses a prior file's path.
type fakeGreetingStorage struct {
	mu        sync.Mutex
	nextPath  int
	saved     map[string][]byte
	types     map[string]string
	saveErr   error // when set, Save fails (exercises the storage-error path)
	removeErr error // when set, Remove fails
}

func newFakeGreetingStorage() *fakeGreetingStorage {
	return &fakeGreetingStorage{saved: map[string][]byte{}, types: map[string]string{}}
}

func (f *fakeGreetingStorage) Save(_ context.Context, home models.HomeNumber, contentType string, audio io.Reader) (string, error) {
	if f.saveErr != nil {
		return "", f.saveErr
	}
	data, err := io.ReadAll(audio)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextPath++
	path := "greetings/" + itoa(int(home)) + "/" + itoa(f.nextPath)
	f.saved[path] = data
	f.types[path] = contentType
	return path, nil
}

func (f *fakeGreetingStorage) Open(_ context.Context, path string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.saved[path]
	if !ok {
		return nil, store.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *fakeGreetingStorage) Remove(_ context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeErr != nil {
		return f.removeErr
	}
	delete(f.saved, path)
	delete(f.types, path)
	return nil
}

func (f *fakeGreetingStorage) savedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saved)
}

// newMachineServiceForTest wires a MachineService over an in-memory greeting
// store and a fake storage volume. The message store is nil because
// SaveGreeting never touches it.
func newMachineServiceForTest(greetings store.GreetingStore, storage GreetingStorage) MachineService {
	return NewMachineService(greetings, nil, storage)
}

// TestSaveGreetingValidation covers Requirement 13.4: an upload that fails type
// or size validation is rejected, and nothing is written to the storage volume
// or the greeting store. Table-driven per the plan.
func TestSaveGreetingValidation(t *testing.T) {
	const home = models.HomeNumber(10001)
	okBody := strings.Repeat("a", 1024)

	tests := []struct {
		name        string
		home        models.HomeNumber
		contentType string
		body        string
		wantErr     error
	}{
		{
			name:        "valid webm clip is accepted",
			home:        home,
			contentType: "audio/webm;codecs=opus",
			body:        okBody,
		},
		{
			name:        "valid ogg clip is accepted",
			home:        home,
			contentType: "audio/ogg",
			body:        okBody,
		},
		{
			name:        "valid mp4 clip is accepted",
			home:        home,
			contentType: "audio/mp4",
			body:        okBody,
		},
		{
			name:        "non-audio content type is rejected",
			home:        home,
			contentType: "application/json",
			body:        okBody,
			wantErr:     ErrInvalidGreeting,
		},
		{
			name:        "video content type is rejected",
			home:        home,
			contentType: "video/webm",
			body:        okBody,
			wantErr:     ErrInvalidGreeting,
		},
		{
			name:        "empty content type is rejected",
			home:        home,
			contentType: "",
			body:        okBody,
			wantErr:     ErrInvalidGreeting,
		},
		{
			name:        "empty clip is rejected",
			home:        home,
			contentType: "audio/webm",
			body:        "",
			wantErr:     ErrInvalidGreeting,
		},
		{
			name:        "oversize clip is rejected",
			home:        home,
			contentType: "audio/webm",
			body:        strings.Repeat("x", models.MaxGreetingBytes+1),
			wantErr:     ErrInvalidGreeting,
		},
		{
			name:        "invalid home number is rejected",
			home:        9999,
			contentType: "audio/webm",
			body:        okBody,
			wantErr:     ErrNumberNotInService,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			greetings := newInMemoryGreetingStore()
			storage := newFakeGreetingStorage()
			svc := newMachineServiceForTest(greetings, storage)

			got, err := svc.SaveGreeting(context.Background(), tt.home, tt.contentType, strings.NewReader(tt.body))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("SaveGreeting err = %v, want %v", err, tt.wantErr)
				}
				// A rejected upload must never reach the volume or the store.
				if n := storage.savedCount(); n != 0 {
					t.Fatalf("rejected greeting wrote %d file(s) to the volume, want 0", n)
				}
				if n := greetings.count(tt.home); n != 0 {
					t.Fatalf("rejected greeting persisted %d row(s), want 0", n)
				}
				return
			}
			if err != nil {
				t.Fatalf("SaveGreeting unexpected err: %v", err)
			}
			if got.ID == "" {
				t.Fatalf("saved greeting has empty id")
			}
			if got.Home != tt.home {
				t.Fatalf("saved greeting home = %d, want %d", got.Home, tt.home)
			}
			// The stored content type is the normalized (parameter-stripped) type.
			wantType := models.NormalizeGreetingContentType(tt.contentType)
			if got.ContentType != wantType {
				t.Fatalf("saved content type = %q, want %q", got.ContentType, wantType)
			}
			// Exactly one file on the volume and one metadata row.
			if n := storage.savedCount(); n != 1 {
				t.Fatalf("volume holds %d file(s), want 1", n)
			}
			if n := greetings.count(tt.home); n != 1 {
				t.Fatalf("store holds %d greeting(s), want 1", n)
			}
		})
	}
}

// TestSaveGreetingReplacesPrevious covers Requirements 13.2 and 13.3: saving a
// new greeting for a home that already has one replaces the previous, leaving
// exactly one active greeting (the metadata row is overwritten, and GetGreeting
// returns the newest).
func TestSaveGreetingReplacesPrevious(t *testing.T) {
	const home = models.HomeNumber(10001)
	greetings := newInMemoryGreetingStore()
	storage := newFakeGreetingStorage()
	svc := newMachineServiceForTest(greetings, storage)
	ctx := context.Background()

	first, err := svc.SaveGreeting(ctx, home, "audio/webm", strings.NewReader("first take"))
	if err != nil {
		t.Fatalf("first save: %v", err)
	}
	second, err := svc.SaveGreeting(ctx, home, "audio/ogg", strings.NewReader("second take"))
	if err != nil {
		t.Fatalf("second save: %v", err)
	}

	// The replace produced a distinct greeting (new id + new storage path).
	if second.ID == first.ID {
		t.Fatalf("replacement reused the id %q, want a new greeting", first.ID)
	}
	if second.StoragePath == first.StoragePath {
		t.Fatalf("replacement reused the storage path %q", first.StoragePath)
	}

	// Exactly one active greeting remains, and it is the newest.
	if n := greetings.count(home); n != 1 {
		t.Fatalf("after replace store holds %d greeting(s), want exactly 1", n)
	}
	active, err := greetings.GetGreeting(ctx, home)
	if err != nil {
		t.Fatalf("get greeting: %v", err)
	}
	if active.ID != second.ID || active.ContentType != "audio/ogg" {
		t.Fatalf("active greeting = %+v, want the second take", active)
	}
}

// TestSaveGreetingStorageFailureDoesNotPersist asserts that when the storage
// volume write fails, no greeting metadata is recorded — the save is all or
// nothing, so a home never ends up with a metadata row pointing at a file that
// was never written.
func TestSaveGreetingStorageFailureDoesNotPersist(t *testing.T) {
	const home = models.HomeNumber(10001)
	greetings := newInMemoryGreetingStore()
	storage := newFakeGreetingStorage()
	storage.saveErr = errors.New("disk full")
	svc := newMachineServiceForTest(greetings, storage)

	if _, err := svc.SaveGreeting(context.Background(), home, "audio/webm", strings.NewReader("take")); err == nil {
		t.Fatalf("SaveGreeting succeeded despite a storage failure")
	}
	if n := greetings.count(home); n != 0 {
		t.Fatalf("storage failure left %d greeting row(s) behind, want 0", n)
	}
}

// --- Inbox / voicemail test doubles ----------------------------------------

// inMemoryMessageStore is a stateful stand-in for store.MessageStore, scoped
// by home like the Postgres backing. addErr, when set, makes AddMessage fail
// (exercises the voicemail write-failure path).
type inMemoryMessageStore struct {
	mu       sync.Mutex
	nextID   int
	messages map[models.HomeNumber][]models.Message
	addErr   error
}

func newInMemoryMessageStore() *inMemoryMessageStore {
	return &inMemoryMessageStore{messages: map[models.HomeNumber][]models.Message{}}
}

func (m *inMemoryMessageStore) AddMessage(_ context.Context, in models.Message) (models.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.addErr != nil {
		return models.Message{}, m.addErr
	}
	m.nextID++
	saved := models.Message{
		ID:          "message-" + itoa(m.nextID),
		Home:        in.Home,
		FromHome:    in.FromHome,
		StoragePath: in.StoragePath,
		Played:      in.Played,
	}
	m.messages[in.Home] = append(m.messages[in.Home], saved)
	return saved, nil
}

func (m *inMemoryMessageStore) ListMessages(_ context.Context, home models.HomeNumber) ([]models.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]models.Message(nil), m.messages[home]...), nil
}

func (m *inMemoryMessageStore) GetMessage(_ context.Context, home models.HomeNumber, id string) (models.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, msg := range m.messages[home] {
		if msg.ID == id {
			return msg, nil
		}
	}
	return models.Message{}, store.ErrNotFound
}

func (m *inMemoryMessageStore) MarkPlayed(_ context.Context, home models.HomeNumber, id string) (models.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, msg := range m.messages[home] {
		if msg.ID == id {
			m.messages[home][i].Played = true
			return m.messages[home][i], nil
		}
	}
	return models.Message{}, store.ErrNotFound
}

func (m *inMemoryMessageStore) DeleteMessage(_ context.Context, home models.HomeNumber, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs := m.messages[home]
	for i, msg := range msgs {
		if msg.ID == id {
			m.messages[home] = append(msgs[:i:i], msgs[i+1:]...)
			return nil
		}
	}
	return store.ErrNotFound
}

func (m *inMemoryMessageStore) CountUnplayed(_ context.Context, home models.HomeNumber) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, msg := range m.messages[home] {
		if !msg.Played {
			n++
		}
	}
	return n, nil
}

func (m *inMemoryMessageStore) count(home models.HomeNumber) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.messages[home])
}

func (m *inMemoryMessageStore) unplayedCount(home models.HomeNumber) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, msg := range m.messages[home] {
		if !msg.Played {
			n++
		}
	}
	return n
}

// recordingMachineBroadcaster captures MESSAGE_WAITING pushes so a test can
// assert the message-waiting indicator was set for the right home.
type recordingMachineBroadcaster struct {
	mu     sync.Mutex
	events []machineWaitingEvent
}

type machineWaitingEvent struct {
	home    models.HomeNumber
	waiting bool
}

func (r *recordingMachineBroadcaster) BroadcastMessageWaiting(home models.HomeNumber, waiting bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, machineWaitingEvent{home: home, waiting: waiting})
}

func (r *recordingMachineBroadcaster) lastWaiting(home models.HomeNumber) (bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i].home == home {
			return r.events[i].waiting, true
		}
	}
	return false, false
}

// TestOpenGreeting covers PR-H1 loading: a home with a saved greeting gets its
// metadata and exactly the stored bytes back; a home on the default greeting
// gets ErrNoGreeting; an invalid home is ErrNumberNotInService.
func TestOpenGreeting(t *testing.T) {
	const home = models.HomeNumber(10001)
	ctx := context.Background()

	t.Run("saved greeting", func(t *testing.T) {
		svc := newMachineServiceForTest(newInMemoryGreetingStore(), newFakeGreetingStorage())
		if _, err := svc.SaveGreeting(ctx, home, "audio/ogg;codecs=opus", strings.NewReader("hello")); err != nil {
			t.Fatalf("SaveGreeting: %v", err)
		}
		g, audio, err := svc.OpenGreeting(ctx, home)
		if err != nil {
			t.Fatalf("OpenGreeting: %v", err)
		}
		defer func() { _ = audio.Close() }()
		got, err := io.ReadAll(audio)
		if err != nil {
			t.Fatalf("read audio: %v", err)
		}
		if string(got) != "hello" || g.ContentType != "audio/ogg" || g.Home != home {
			t.Fatalf("OpenGreeting = (%+v, %q), want home %d, audio/ogg, %q", g, got, home, "hello")
		}
	})

	tests := []struct {
		name string
		home models.HomeNumber
		want error
	}{
		{name: "default greeting", home: home, want: ErrNoGreeting},
		{name: "invalid home", home: models.HomeNumber(1), want: ErrNumberNotInService},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newMachineServiceForTest(newInMemoryGreetingStore(), newFakeGreetingStorage())
			if _, _, err := svc.OpenGreeting(ctx, tt.home); !errors.Is(err, tt.want) {
				t.Fatalf("OpenGreeting err = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestDeleteGreeting covers PR-H1 reset: deleting removes the row and the
// audio file so the home is back on the default (OpenGreeting and
// VoicemailGreeting both report ErrNoGreeting), and a second delete is a
// no-op success.
func TestDeleteGreeting(t *testing.T) {
	const home = models.HomeNumber(10001)
	ctx := context.Background()
	greetings := newInMemoryGreetingStore()
	storage := newFakeGreetingStorage()
	svc := newMachineService(greetings, newInMemoryMessageStore(), storage)

	if _, err := svc.SaveGreeting(ctx, home, "audio/webm", strings.NewReader("hello")); err != nil {
		t.Fatalf("SaveGreeting: %v", err)
	}
	if err := svc.DeleteGreeting(ctx, home); err != nil {
		t.Fatalf("DeleteGreeting: %v", err)
	}
	if greetings.count(home) != 0 {
		t.Fatalf("greeting row still present after delete")
	}
	if storage.savedCount() != 0 {
		t.Fatalf("greeting file still present after delete (%d files)", storage.savedCount())
	}
	if _, _, err := svc.OpenGreeting(ctx, home); !errors.Is(err, ErrNoGreeting) {
		t.Fatalf("OpenGreeting after delete err = %v, want ErrNoGreeting", err)
	}
	offer, err := svc.StartVoicemail(ctx, home, models.HomeNumber(10002), "m-caller")
	if err != nil {
		t.Fatalf("StartVoicemail: %v", err)
	}
	if offer.HasGreeting {
		t.Fatalf("voicemail offer HasGreeting = true after delete, want default prompt")
	}
	if _, _, err := svc.VoicemailGreeting(ctx, offer.Token); !errors.Is(err, ErrNoGreeting) {
		t.Fatalf("VoicemailGreeting after delete err = %v, want ErrNoGreeting", err)
	}

	// Idempotent: nothing left to delete is still a success.
	if err := svc.DeleteGreeting(ctx, home); err != nil {
		t.Fatalf("second DeleteGreeting = %v, want nil", err)
	}
	if err := svc.DeleteGreeting(ctx, models.HomeNumber(1)); !errors.Is(err, ErrNumberNotInService) {
		t.Fatalf("DeleteGreeting(invalid home) err = %v, want ErrNumberNotInService", err)
	}
}

// TestDeleteGreetingFileFailure: the row is removed first, so a failed file
// removal still leaves the home on the default greeting (no row pointing at a
// missing file), and the error is reported.
func TestDeleteGreetingFileFailure(t *testing.T) {
	const home = models.HomeNumber(10001)
	ctx := context.Background()
	greetings := newInMemoryGreetingStore()
	storage := newFakeGreetingStorage()
	svc := newMachineServiceForTest(greetings, storage)
	if _, err := svc.SaveGreeting(ctx, home, "audio/webm", strings.NewReader("hello")); err != nil {
		t.Fatalf("SaveGreeting: %v", err)
	}
	storage.removeErr = errors.New("disk busy")

	if err := svc.DeleteGreeting(ctx, home); err == nil {
		t.Fatalf("DeleteGreeting with a failing file removal = nil, want error")
	}
	if greetings.count(home) != 0 {
		t.Fatalf("greeting row still present after delete")
	}
}
