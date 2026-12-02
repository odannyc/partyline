package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// Voicemail recorded in the caller's browser (PR-F6 / D-PR-F6).
//
// When a ringing call times out, the call service asks the machine service to
// StartVoicemail. That mints a random, single-use, expiring voicemail token
// bound to (callee home, caller home, caller member) and returns a
// VoicemailOffer, which the call service delivers to the dialing member's
// browser as MACHINE_ANSWERED. The browser then:
//
//  1. fetches the callee's greeting with the token (VoicemailGreeting; does not
//     consume the token),
//  2. plays it (or a default prompt) and the beep, records the caller's mic,
//  3. uploads the clip with the token (LeaveVoicemail), which validates it,
//     stores it on the storage volume, writes EXACTLY ONE inbox Message for the
//     callee home with FromHome = caller home, marks the token used, and
//     refreshes the callee's message-waiting indicator.
//
// The token is the only credential on those two endpoints (the caller belongs
// to a different home, so it has no session for the callee). It grants the one
// greeting download and the one message upload and nothing else.
//
// Storage choice: tokens live in memory in this service. The backend runs as a
// single instance (live call state is already in memory), a token lives for a
// few minutes, and a restart also ends the call that minted it, so a token lost
// to a restart costs at most the one message being recorded at that moment
// (the upload gets 404). A table would add a migration and queries to survive
// a window that short.

const (
	// voicemailMaxSeconds is the longest message a caller may leave.
	voicemailMaxSeconds = models.MaxMessageSeconds
	// voicemailTTLMargin is added to the maximum message length to get the
	// token lifetime. It covers greeting playback before recording starts (a
	// greeting of up to about a minute), the beep, and the upload after the
	// caller hangs up.
	voicemailTTLMargin = 90 * time.Second
	// VoicemailTokenTTL is how long a voicemail token stays valid after the
	// machine answers: max message length plus voicemailTTLMargin (3m30s).
	VoicemailTokenTTL = time.Duration(voicemailMaxSeconds)*time.Second + voicemailTTLMargin
	// voicemailDurationSlack is how far a client-declared recording duration
	// may exceed the maximum before it is rejected (MediaRecorder stop timing
	// and timeslice rounding).
	voicemailDurationSlack = 5 * time.Second
	// voicemailTombstone is how long a used or expired token is remembered
	// after its expiry, so a replay or late upload is answered "gone" (410)
	// rather than "unknown" (404). After that the entry is pruned.
	voicemailTombstone = 10 * time.Minute
	// voicemailTokenBytes is the token's entropy: 256 random bits.
	voicemailTokenBytes = 32
)

// Voicemail failure modes. The server layer maps them to status codes without
// matching on strings.
var (
	// ErrVoicemailNotFound: the token was never issued (or was pruned long
	// after expiry). -> 404.
	ErrVoicemailNotFound = errors.New("partyline/services: voicemail token not found")
	// ErrVoicemailGone: the token expired or was already used. -> 410.
	ErrVoicemailGone = errors.New("partyline/services: voicemail token expired or already used")
	// ErrVoicemailInProgress: another upload with the same token is being
	// stored right now. -> 409.
	ErrVoicemailInProgress = errors.New("partyline/services: a message upload for this token is already in progress")
	// ErrNoGreeting: the callee home has not recorded a greeting; the browser
	// plays its default prompt. -> 404.
	ErrNoGreeting = errors.New("partyline/services: home has no greeting")
	// ErrVoicemailUnsupportedType: the upload's Content-Type is not an accepted
	// audio container. -> 415.
	ErrVoicemailUnsupportedType = errors.New("partyline/services: message must be an audio clip")
	// ErrVoicemailEmpty: the upload body was empty. -> 400.
	ErrVoicemailEmpty = errors.New("partyline/services: message recording is empty")
	// ErrVoicemailTooLarge: the upload exceeds models.MaxMessageBytes. -> 413.
	ErrVoicemailTooLarge = errors.New("partyline/services: message recording is too large")
	// ErrVoicemailTooLong: the declared duration exceeds the maximum message
	// length plus slack. -> 413.
	ErrVoicemailTooLong = errors.New("partyline/services: message recording is too long")
)

// VoicemailOffer is what the caller's browser needs to leave a message after
// the machine answers. The call service sends it to the dialing member as
// MACHINE_ANSWERED.
type VoicemailOffer struct {
	// Token authenticates the greeting download and the message upload.
	Token string
	// CalleeHome is the home the message is for.
	CalleeHome models.HomeNumber
	// MaxSeconds is the longest message the caller may record.
	MaxSeconds int
	// HasGreeting reports whether the callee recorded a greeting; when false
	// the browser plays its default prompt instead of fetching one.
	HasGreeting bool
	// ExpiresAt is when the token stops being accepted.
	ExpiresAt time.Time
}

// VoicemailUpload is one recorded message posted with a voicemail token.
type VoicemailUpload struct {
	// ContentType is the MediaRecorder MIME type (e.g. "audio/webm;codecs=opus").
	ContentType string
	// Duration is the recording length the client declares; zero means not
	// declared. The size limit is the hard bound either way.
	Duration time.Duration
	// Audio is the recorded clip.
	Audio io.Reader
}

// voicemailTicket is the server-side state behind one voicemail token. The
// caller member is recorded with the binding (the hub delivers the token to
// that member's connection only); the upload itself needs only the two homes.
type voicemailTicket struct {
	callee       models.HomeNumber
	callerHome   models.HomeNumber
	callerMember models.MemberID
	expiresAt    time.Time
	// uploading is set while an upload holds the token (between reserve and
	// commit/release) so a concurrent second upload cannot also write.
	uploading bool
	// used is set once an upload wrote its Message; the token is then spent.
	used bool
}

// randomVoicemailToken returns 256 random bits, base64url-encoded without
// padding (43 URL-safe characters).
func randomVoicemailToken() (string, error) {
	var b [voicemailTokenBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("partyline/services: voicemail token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// StartVoicemail mints a voicemail token for a caller whose call to callee rang
// out (PR-F6). It satisfies the call service's MachineRouter port. The greeting
// lookup only decides HasGreeting: a missing greeting (or a failed lookup) is
// not fatal, the browser then plays its default prompt.
func (s *machineService) StartVoicemail(ctx context.Context, callee, callerHome models.HomeNumber, callerMember models.MemberID) (VoicemailOffer, error) {
	if !callee.Valid() {
		return VoicemailOffer{}, ErrNumberNotInService
	}
	hasGreeting := false
	if _, err := s.greetings.GetGreeting(ctx, callee); err == nil {
		hasGreeting = true
	}

	token, err := s.newToken()
	if err != nil {
		return VoicemailOffer{}, err
	}
	now := s.now()
	expires := now.Add(VoicemailTokenTTL)

	s.mu.Lock()
	s.pruneVoicemailsLocked(now)
	s.voicemails[token] = &voicemailTicket{
		callee:       callee,
		callerHome:   callerHome,
		callerMember: callerMember,
		expiresAt:    expires,
	}
	s.mu.Unlock()

	return VoicemailOffer{
		Token:       token,
		CalleeHome:  callee,
		MaxSeconds:  voicemailMaxSeconds,
		HasGreeting: hasGreeting,
		ExpiresAt:   expires,
	}, nil
}

// VoicemailGreeting streams the callee home's greeting for a valid voicemail
// token, returning the reader and the greeting's content type. It does NOT
// consume the token: the browser downloads the greeting first and uploads the
// message afterwards. A home with no greeting yields ErrNoGreeting. The caller
// owns the returned reader and must close it.
func (s *machineService) VoicemailGreeting(ctx context.Context, token string) (io.ReadCloser, string, error) {
	s.mu.Lock()
	t, err := s.validTicketLocked(token, s.now())
	var callee models.HomeNumber
	if err == nil {
		callee = t.callee
	}
	s.mu.Unlock()
	if err != nil {
		return nil, "", err
	}

	g, err := s.greetings.GetGreeting(ctx, callee)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, "", ErrNoGreeting
		}
		return nil, "", fmt.Errorf("partyline/services: load greeting: %w", err)
	}
	audio, err := s.storage.Open(ctx, g.StoragePath)
	if err != nil {
		return nil, "", fmt.Errorf("partyline/services: open greeting audio: %w", err)
	}
	return audio, g.ContentType, nil
}

// LeaveVoicemail stores a caller's recorded message for the token's callee
// home and writes exactly one inbox Message (FromHome = the token's caller
// home), then refreshes the callee's message-waiting indicator.
//
// Order of checks: the token (unknown 404 / gone 410), then the payload (type,
// declared duration, size, emptiness), all before anything is written. The
// token is then reserved atomically, the clip saved and the Message written,
// and only on success is the token marked used. If saving or writing fails the
// reservation is released, so the browser can retry with the same token until
// it expires. Concurrent uploads with one token yield at most one Message.
func (s *machineService) LeaveVoicemail(ctx context.Context, token string, up VoicemailUpload) (models.Message, error) {
	// Fail fast on a bad token before reading the body.
	s.mu.Lock()
	_, err := s.validTicketLocked(token, s.now())
	s.mu.Unlock()
	if err != nil {
		return models.Message{}, err
	}

	if !models.ValidGreetingContentType(up.ContentType) {
		return models.Message{}, ErrVoicemailUnsupportedType
	}
	if up.Duration < 0 || up.Duration > time.Duration(voicemailMaxSeconds)*time.Second+voicemailDurationSlack {
		return models.Message{}, ErrVoicemailTooLong
	}
	if up.Audio == nil {
		return models.Message{}, ErrVoicemailEmpty
	}
	data, err := io.ReadAll(io.LimitReader(up.Audio, models.MaxMessageBytes+1))
	if err != nil {
		return models.Message{}, fmt.Errorf("partyline/services: read message: %w", err)
	}
	switch {
	case len(data) == 0:
		return models.Message{}, ErrVoicemailEmpty
	case len(data) > models.MaxMessageBytes:
		return models.Message{}, ErrVoicemailTooLarge
	}

	// Reserve the token. The re-check under the lock covers a token that
	// expired, was used, or is being uploaded by a concurrent request while
	// this one read its body.
	s.mu.Lock()
	t, err := s.validTicketLocked(token, s.now())
	if err == nil && t.uploading {
		err = ErrVoicemailInProgress
	}
	if err != nil {
		s.mu.Unlock()
		return models.Message{}, err
	}
	t.uploading = true
	callee, caller := t.callee, t.callerHome
	s.mu.Unlock()

	msg, err := s.writeVoicemail(ctx, callee, caller, models.NormalizeGreetingContentType(up.ContentType), data)

	s.mu.Lock()
	t.uploading = false
	if err == nil {
		t.used = true
	}
	s.mu.Unlock()
	if err != nil {
		return models.Message{}, err
	}

	// The upload succeeded; a failed indicator recount must not make the
	// browser retry (the token is spent), so fall back to "waiting" — there is
	// at least the one unplayed message just written.
	if err := s.refreshMessageWaiting(ctx, callee); err != nil && s.bcast != nil {
		s.bcast.BroadcastMessageWaiting(callee, true)
	}
	return msg, nil
}

// writeVoicemail saves the clip on the storage volume and writes the one inbox
// Message for callee.
func (s *machineService) writeVoicemail(ctx context.Context, callee, caller models.HomeNumber, contentType string, data []byte) (models.Message, error) {
	path, err := s.storage.Save(ctx, callee, contentType, bytes.NewReader(data))
	if err != nil {
		return models.Message{}, fmt.Errorf("partyline/services: store message audio: %w", err)
	}
	from := caller
	msg, err := s.messages.AddMessage(ctx, models.Message{
		Home:        callee,
		FromHome:    &from,
		StoragePath: path,
		Played:      false,
	})
	if err != nil {
		return models.Message{}, fmt.Errorf("partyline/services: write message: %w", err)
	}
	return msg, nil
}

// validTicketLocked returns the ticket for token when it can still be used:
// ErrVoicemailNotFound when it was never issued (or has been pruned),
// ErrVoicemailGone when it expired or was used. s.mu must be held.
func (s *machineService) validTicketLocked(token string, now time.Time) (*voicemailTicket, error) {
	t, ok := s.voicemails[token]
	if !ok || token == "" {
		return nil, ErrVoicemailNotFound
	}
	if t.used || !now.Before(t.expiresAt) {
		return nil, ErrVoicemailGone
	}
	return t, nil
}

// pruneVoicemailsLocked drops tickets whose tombstone period has passed so the
// registry cannot grow without bound. s.mu must be held.
func (s *machineService) pruneVoicemailsLocked(now time.Time) {
	for token, t := range s.voicemails {
		if now.After(t.expiresAt.Add(voicemailTombstone)) {
			delete(s.voicemails, token)
		}
	}
}
