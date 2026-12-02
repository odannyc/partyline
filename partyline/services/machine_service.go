package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// machineService is the default MachineService implementation. It owns a home's
// single outgoing greeting, the voicemail path (on ring-out it mints a
// single-use voicemail token; the caller's browser plays the greeting, records
// the message, and uploads it with that token, which writes one inbox Message —
// see voicemail.go), and the message-waiting indicator (derived from the inbox:
// set while at least one unplayed message exists).
type machineService struct {
	greetings store.GreetingStore
	messages  store.MessageStore
	storage   GreetingStorage
	bcast     MachineBroadcaster

	// now is the clock voicemail tokens expire against (WithMachineClock);
	// newToken mints the random token value.
	now      func() time.Time
	newToken func() (string, error)

	// mu guards the voicemail token registry. Tokens are live, per-process
	// state (see voicemail.go for why they are held in memory); the durable
	// record is the inbox Message written by a successful upload.
	mu         sync.Mutex
	voicemails map[string]*voicemailTicket
}

// MachineBroadcaster is the narrow port the machine service needs to push the
// message-waiting indicator to a home's members. The WebSocket hub (in the
// server package) implements it; declaring it here (consumer side) keeps the
// dependency pointing inward. A nil broadcaster is tolerated (the push is
// skipped) so the service stays unit-testable in isolation.
type MachineBroadcaster interface {
	// BroadcastMessageWaiting pushes the current message-waiting state to every
	// present member of home so their answering-machine light reflects it.
	BroadcastMessageWaiting(home models.HomeNumber, waiting bool)
}

// GreetingStorage abstracts the storage volume (PARTYLINE_STORAGE_DIR: a Docker
// volume locally, the Render persistent disk in production) where greeting and
// message audio files live. Save persists the clip and returns an opaque
// storage path that is recorded in the greeting or message metadata; Open reads
// it back for playback. contentType is passed so the implementation can choose
// a sensible file extension, but the service has already validated it before
// calling.
// Remove deletes a stored clip; a path that no longer exists is not an error,
// so removing twice is safe.
type GreetingStorage interface {
	Save(ctx context.Context, home models.HomeNumber, contentType string, audio io.Reader) (path string, err error)
	Open(ctx context.Context, path string) (io.ReadCloser, error)
	Remove(ctx context.Context, path string) error
}

// MachineOption customizes a machineService at construction. Production code
// wires the message-waiting broadcaster; tests inject recording fakes (or leave
// them nil for the no-op path) and a controllable clock.
type MachineOption func(*machineService)

// WithMachineBroadcaster injects the port used to push the message-waiting
// indicator. The hub satisfies it; the composition root wires it in once the
// hub exists. A nil broadcaster is tolerated (the push is skipped).
func WithMachineBroadcaster(b MachineBroadcaster) MachineOption {
	return func(s *machineService) {
		if b != nil {
			s.bcast = b
		}
	}
}

// WithMachineClock injects the clock voicemail tokens are minted and expired
// against. Production uses time.Now (the default); tests pass a controllable
// clock to exercise expiry without waiting. A nil clock is ignored.
func WithMachineClock(now func() time.Time) MachineOption {
	return func(s *machineService) {
		if now != nil {
			s.now = now
		}
	}
}

// NewMachineService constructs a MachineService over the greeting/message
// stores and the storage volume, plus optional ports (the message-waiting
// broadcaster, a clock) wired from the composition root. The optional ports
// default to no-ops / the wall clock so the service is unit-testable in
// isolation.
func NewMachineService(greetings store.GreetingStore, messages store.MessageStore, storage GreetingStorage, opts ...MachineOption) MachineService {
	return newMachineService(greetings, messages, storage, opts...)
}

// newMachineService is the concrete constructor returning the unexported type
// so tests in this package can reach the token registry without a type
// assertion.
func newMachineService(greetings store.GreetingStore, messages store.MessageStore, storage GreetingStorage, opts ...MachineOption) *machineService {
	s := &machineService{
		greetings:  greetings,
		messages:   messages,
		storage:    storage,
		now:        time.Now,
		newToken:   randomVoicemailToken,
		voicemails: make(map[string]*voicemailTicket),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// SetMachineBroadcaster late-binds the message-waiting broadcaster. Like the
// call/presence broadcasters, the hub that implements it is constructed
// alongside the service at the composition root, so the service can be built
// first and wired after the hub exists.
func (s *machineService) SetMachineBroadcaster(b MachineBroadcaster) {
	if b != nil {
		s.bcast = b
	}
}

// SaveGreeting validates a browser-recorded greeting and stores it as the
// home's single active greeting, replacing any previous one (Req 13.2, 13.3).
//
// Validation runs BEFORE anything is persisted so a bad upload never reaches
// the storage volume (Req 13.4): the content type must be an accepted audio
// container and the clip must be non-empty and within models.MaxGreetingBytes.
// The size check is streaming — the reader is capped at MaxGreetingBytes+1 so
// an oversize clip is rejected without buffering the whole thing in memory, and
// a zero-length body is rejected as "not a recording".
//
// Once validated, the (already buffered) clip is handed to the storage volume,
// then the returned path is recorded in the GreetingStore. The store upserts by
// home_number, so writing a new row for a home that already has a greeting
// replaces the previous metadata, keeping exactly one active greeting per home.
func (s *machineService) SaveGreeting(ctx context.Context, home models.HomeNumber, contentType string, audio io.Reader) (models.Greeting, error) {
	if !home.Valid() {
		return models.Greeting{}, ErrNumberNotInService
	}
	if !models.ValidGreetingContentType(contentType) {
		return models.Greeting{}, ErrInvalidGreeting
	}

	// Read the clip up to one byte past the limit so we can both enforce the
	// size ceiling and reject an empty body without trusting a caller-supplied
	// length. io.LimitReader caps the read; a full MaxGreetingBytes+1 means the
	// source had more to give and is therefore too large.
	data, err := io.ReadAll(io.LimitReader(audio, models.MaxGreetingBytes+1))
	if err != nil {
		return models.Greeting{}, fmt.Errorf("partyline/services: read greeting: %w", err)
	}
	if !models.ValidGreetingSize(int64(len(data))) {
		return models.Greeting{}, ErrInvalidGreeting
	}

	normalizedType := models.NormalizeGreetingContentType(contentType)
	path, err := s.storage.Save(ctx, home, normalizedType, bytes.NewReader(data))
	if err != nil {
		return models.Greeting{}, fmt.Errorf("partyline/services: store greeting audio: %w", err)
	}

	saved, err := s.greetings.SaveGreeting(ctx, models.Greeting{
		Home:        home,
		StoragePath: path,
		ContentType: normalizedType,
	})
	if err != nil {
		return models.Greeting{}, fmt.Errorf("partyline/services: persist greeting: %w", err)
	}
	return saved, nil
}

// OpenGreeting returns a home's custom greeting metadata and its audio so a
// member can review it (PR-H1). A home on the default greeting yields
// ErrNoGreeting. The caller owns the returned reader and must close it.
func (s *machineService) OpenGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, io.ReadCloser, error) {
	if !home.Valid() {
		return models.Greeting{}, nil, ErrNumberNotInService
	}
	g, err := s.greetings.GetGreeting(ctx, home)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return models.Greeting{}, nil, ErrNoGreeting
		}
		return models.Greeting{}, nil, fmt.Errorf("partyline/services: load greeting: %w", err)
	}
	audio, err := s.storage.Open(ctx, g.StoragePath)
	if err != nil {
		return models.Greeting{}, nil, fmt.Errorf("partyline/services: open greeting audio: %w", err)
	}
	return g, audio, nil
}

// DeleteGreeting switches a home back to the default greeting (PR-H1): it
// removes the greeting row, so callers hear the default prompt from then on,
// and then the audio file. It is idempotent: a home already on the default
// returns nil. The row goes first so a failed file removal can never leave a
// row pointing at a missing file.
func (s *machineService) DeleteGreeting(ctx context.Context, home models.HomeNumber) error {
	if !home.Valid() {
		return ErrNumberNotInService
	}
	g, err := s.greetings.DeleteGreeting(ctx, home)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("partyline/services: delete greeting: %w", err)
	}
	if err := s.storage.Remove(ctx, g.StoragePath); err != nil {
		return fmt.Errorf("partyline/services: remove greeting audio: %w", err)
	}
	return nil
}

// ListMessages returns a home's inbox newest-first so any present member can
// see the household's messages (Req 15.1). The read is scoped to the home by
// the store, so it never surfaces another home's messages.
func (s *machineService) ListMessages(ctx context.Context, home models.HomeNumber) ([]models.Message, error) {
	if !home.Valid() {
		return nil, ErrNumberNotInService
	}
	messages, err := s.messages.ListMessages(ctx, home)
	if err != nil {
		return nil, fmt.Errorf("partyline/services: list messages: %w", err)
	}
	return messages, nil
}

// PlayMessage streams back a message's recorded audio so any present member can
// play it (Req 15.2). Playing a message marks it played and recomputes the
// message-waiting indicator: once every message has been played the indicator
// clears (Req 15.4, 15.5). The message is marked played BEFORE the audio is
// opened so the indicator reflects the member having heard it; a missing id (or
// one belonging to another home) returns ErrMessageNotFound. The caller owns
// the returned reader and must close it.
func (s *machineService) PlayMessage(ctx context.Context, home models.HomeNumber, id string) (io.ReadCloser, error) {
	if !home.Valid() {
		return nil, ErrNumberNotInService
	}
	msg, err := s.messages.MarkPlayed(ctx, home, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrMessageNotFound
		}
		return nil, fmt.Errorf("partyline/services: mark message played: %w", err)
	}

	// The played message may have been the last unplayed one; recompute and push
	// the indicator so the message light clears when none remain (Req 15.5).
	if err := s.refreshMessageWaiting(ctx, home); err != nil {
		return nil, err
	}

	audio, err := s.storage.Open(ctx, msg.StoragePath)
	if err != nil {
		return nil, fmt.Errorf("partyline/services: open message audio: %w", err)
	}
	return audio, nil
}

// DeleteMessage removes a message from a home's inbox so any present member can
// manage it (Req 15.3), then recomputes the message-waiting indicator —
// deleting the last unplayed message clears it (Req 15.4, 15.5). A missing id
// (or one belonging to another home) returns ErrMessageNotFound.
func (s *machineService) DeleteMessage(ctx context.Context, home models.HomeNumber, id string) error {
	if !home.Valid() {
		return ErrNumberNotInService
	}
	if err := s.messages.DeleteMessage(ctx, home, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrMessageNotFound
		}
		return fmt.Errorf("partyline/services: delete message: %w", err)
	}
	return s.refreshMessageWaiting(ctx, home)
}

// refreshMessageWaiting recomputes the message-waiting indicator from the inbox
// (set while at least one unplayed message remains, cleared at zero — Req 15.4,
// 15.5) and pushes the current state to the home's members. A nil broadcaster
// is tolerated (the push is skipped) so the service stays unit-testable.
func (s *machineService) refreshMessageWaiting(ctx context.Context, home models.HomeNumber) error {
	unplayed, err := s.messages.CountUnplayed(ctx, home)
	if err != nil {
		return fmt.Errorf("partyline/services: count unplayed messages: %w", err)
	}
	if s.bcast != nil {
		s.bcast.BroadcastMessageWaiting(home, unplayed > 0)
	}
	return nil
}

// Compile-time assertions that the default implementation satisfies the
// service interface and the call service's machine port.
var (
	_ MachineService = (*machineService)(nil)
	_ MachineRouter  = (*machineService)(nil)
)
