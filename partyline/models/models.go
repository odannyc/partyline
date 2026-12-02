// Package models holds the pure domain types for Party Line: homes, members,
// phonebook contacts, the line/call state, and the answering machine. It is the
// innermost layer of the onion architecture and MUST NOT import the service,
// store, server, or any framework/I-O packages. Dependencies point inward, so
// everything else may depend on models but models depends on nothing in this
// module.
package models

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Home Number bounds. A Home Number is a 5-digit integer in the inclusive
// range [MinHomeNumber, MaxHomeNumber]. Numbers are allocated RANDOMLY in the
// application layer (not a database sequence) so they are not guessable or
// enumerable (PR-2); uniqueness is enforced by the primary-key constraint.
const (
	// MinHomeNumber is the lowest value a Home Number may take.
	MinHomeNumber = 10000
	// MaxHomeNumber is the highest value a Home Number may take (5 digits).
	MaxHomeNumber = 99999
)

// HomeNumber is the 5-digit identifier that is simultaneously a home's address,
// phone number, and login. Valid values are in [MinHomeNumber, MaxHomeNumber].
type HomeNumber int

// Valid reports whether the home number is a well-formed 5-digit number in the
// accepted range [MinHomeNumber, MaxHomeNumber].
func (n HomeNumber) Valid() bool {
	return int(n) >= MinHomeNumber && int(n) <= MaxHomeNumber
}

// House-key format. A House Key is an 8-character alphanumeric string drawn
// from the uppercase hex alphabet [0-9A-F] (PR-3), e.g. "13A4B82F". It is
// stored and compared as this canonical string; any grouped display (e.g.
// "13A4-B82F") is a frontend-only concern and is never part of the stored or
// hashed value. The alphanumeric key gives a far larger keyspace than the old
// 8-digit integer.
const (
	// HouseKeyLength is the exact number of characters in a canonical House Key.
	HouseKeyLength = 8
	// houseKeyAlphabet is the set of characters a House Key may contain after
	// normalization: uppercase hexadecimal.
	houseKeyAlphabet = "0123456789ABCDEF"
)

// HouseKey is the single shared secret for a home: an 8-character alphanumeric
// string shown to the creator exactly once and persisted only as a
// cryptographic hash.
type HouseKey string

// NormalizeHouseKey canonicalizes a user-supplied key: it strips hyphens and
// whitespace and uppercases the remainder, so "13a4-b82f", "13A4-B82F", and
// "13A4B82F" all canonicalize to "13A4B82F". The canonical form is what is
// hashed, stored, and compared.
func NormalizeHouseKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '-' || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}

// ValidHouseKey reports whether s is a well-formed House Key after
// normalization: exactly HouseKeyLength characters, each in the uppercase hex
// alphabet [0-9A-F].
func ValidHouseKey(s string) bool {
	n := NormalizeHouseKey(s)
	if len(n) != HouseKeyLength {
		return false
	}
	for _, r := range n {
		if !strings.ContainsRune(houseKeyAlphabet, r) {
			return false
		}
	}
	return true
}

// Valid reports whether the key is a well-formed 8-character alphanumeric house
// key after normalization.
func (k HouseKey) Valid() bool { return ValidHouseKey(string(k)) }

// Normalized returns the canonical form of the key (uppercased, hyphens and
// whitespace stripped) as a HouseKey.
func (k HouseKey) Normalized() HouseKey { return HouseKey(NormalizeHouseKey(string(k))) }

// Home is a virtual household — the place a call reaches. Name is the
// household's display name (PR-G7), shown in the home header and as caller ID;
// it is "" for homes created before names existed (and for API clients that
// create a home without one), in which case only the number is shown.
type Home struct {
	Number    HomeNumber
	Name      string
	KeyHash   []byte
	CreatedAt time.Time
}

// MaxHomeNameLen is the largest home name accepted after trimming, counted in
// runes (user-perceived characters) like MaxMemberNameLen (PR-G7).
const MaxHomeNameLen = 50

// NormalizeHomeName canonicalizes a home name by trimming surrounding
// whitespace. Internal spacing and case are preserved as typed.
func NormalizeHomeName(name string) string {
	return strings.TrimSpace(name)
}

// ValidHomeName reports whether name is an acceptable home name after
// normalization: 1..MaxHomeNameLen runes (PR-G7).
func ValidHomeName(name string) bool {
	count := utf8.RuneCountInString(NormalizeHomeName(name))
	return count >= 1 && count <= MaxHomeNameLen
}

// MemberID uniquely identifies a member within the system.
type MemberID string

// Member is a person present in a home, identified by a freeform name scoped to
// that home. Members have no individual password.
type Member struct {
	ID         MemberID
	Home       HomeNumber
	Name       string
	LastSeenAt time.Time
}

// MaxMemberNameLen is the largest member name accepted after normalization,
// counted in runes (user-perceived characters), not bytes. "100 characters"
// therefore means 100 code points — a multi-byte/unicode name (e.g. emoji or
// accented letters) is bounded by the same visible length a user types, not by
// its UTF-8 byte size (PR-7 / D-PR-7).
const MaxMemberNameLen = 100

// NormalizeMemberName trims surrounding whitespace from a proposed member name.
// Identity is keyed on (home, name), so trimming keeps " Alice " and "Alice"
// from resolving to two distinct members. The returned string is what should be
// stored and matched against. Normalization is trim-only — length is enforced
// separately by ValidMemberName.
func NormalizeMemberName(name string) string {
	return strings.TrimSpace(name)
}

// ValidMemberName reports whether name is an acceptable member identity after
// normalization: freeform, but 1..MaxMemberNameLen characters (PR-7). A member
// has no password, so the name is the sole identity input and must be present
// (at least one character) while staying within the upper bound. Length is
// measured in runes via utf8.RuneCountInString so the limit counts
// user-perceived characters rather than UTF-8 bytes.
func ValidMemberName(name string) bool {
	n := NormalizeMemberName(name)
	count := utf8.RuneCountInString(n)
	return count >= 1 && count <= MaxMemberNameLen
}

// Contact is a single saved phonebook entry mapping a name to a target home.
// It belongs to exactly one owning home (Home); Number is the dialable target
// Home Number. A contact's target must be a valid 5-digit Home Number
// (Number.Valid()); the phonebook is per-home and never a global directory.
type Contact struct {
	ID     string
	Home   HomeNumber
	Name   string
	Number HomeNumber
}

// NormalizeContactName trims surrounding whitespace from a proposed contact
// name so " Mom " and "Mom" are stored and displayed the same way.
func NormalizeContactName(name string) string {
	return strings.TrimSpace(name)
}

// ValidContactName reports whether name is acceptable for a phonebook contact
// after normalization: freeform, but non-empty (a contact needs a label).
func ValidContactName(name string) bool {
	return NormalizeContactName(name) != ""
}

// AnsweringMachine is the per-home answering subsystem: it owns the single
// outgoing Greeting and the inbox of recorded Messages. It is a thin domain
// aggregate (the heavy lifting lives in MachineService) that gives the greeting
// and inbox a named home. A home has exactly one AnsweringMachine; MessageWaiting
// is true while at least one unplayed Message sits in the inbox.
type AnsweringMachine struct {
	Home           HomeNumber
	Greeting       *Greeting // nil until a greeting has been recorded
	MessageWaiting bool
}

// Greeting is the single outgoing recording of a home's answering machine.
type Greeting struct {
	ID          string
	Home        HomeNumber
	StoragePath string
	ContentType string // the audio MIME type of the stored clip
	CreatedAt   time.Time
}

// Greeting upload bounds and the audio content types a recorded greeting may
// use. The frontend records with MediaRecorder, which produces one of these
// container types depending on the browser; anything else (or an oversize
// clip) is rejected before it is stored. MaxGreetingBytes caps a single
// greeting so a runaway upload cannot fill the storage volume.
const (
	// MaxGreetingBytes is the largest greeting clip accepted (5 MiB). A short
	// household greeting is far smaller; this is a generous safety ceiling.
	MaxGreetingBytes = 5 << 20
)

// allowedGreetingTypes is the set of audio MIME types a greeting may carry.
// These are the container types MediaRecorder emits across the supported
// browsers (WebM/Opus in Chromium/Firefox, MP4/AAC and MPEG in Safari, plus
// Ogg and WAV). A parameterized type such as "audio/webm;codecs=opus" is
// normalized to its base "audio/webm" before the lookup.
var allowedGreetingTypes = map[string]bool{
	"audio/webm":  true,
	"audio/ogg":   true,
	"audio/mp4":   true,
	"audio/mpeg":  true,
	"audio/wav":   true,
	"audio/wave":  true,
	"audio/x-wav": true,
}

// NormalizeGreetingContentType lowercases a MIME type and strips any parameters
// (e.g. the "codecs=..." MediaRecorder appends), returning the bare type so
// validation matches on the container alone. Surrounding whitespace is trimmed.
func NormalizeGreetingContentType(contentType string) string {
	ct := strings.TrimSpace(contentType)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.ToLower(strings.TrimSpace(ct))
}

// ValidGreetingContentType reports whether contentType is an accepted greeting
// audio type after normalization. An empty or unrecognized type is rejected so
// a non-audio upload never reaches the storage volume (Req 13.4).
func ValidGreetingContentType(contentType string) bool {
	return allowedGreetingTypes[NormalizeGreetingContentType(contentType)]
}

// ValidGreetingSize reports whether a greeting of size bytes is within the
// accepted bounds: strictly positive (an empty clip is not a recording) and no
// larger than MaxGreetingBytes (Req 13.4).
func ValidGreetingSize(size int64) bool {
	return size > 0 && size <= MaxGreetingBytes
}

// Voicemail upload bounds (PR-F6). The caller's browser records the message
// with MediaRecorder and uploads it, so the same audio container types as a
// greeting are accepted (ValidGreetingContentType).
const (
	// MaxMessageSeconds is the longest message a caller may leave. The browser
	// stops recording at this length; the server rejects a declared duration
	// beyond it (plus a small timing margin).
	MaxMessageSeconds = 120
	// MaxMessageBytes is the largest message clip accepted (5 MiB). Two minutes
	// of Opus/AAC voice is well under 2 MiB; this is the hard upload limit.
	MaxMessageBytes = 5 << 20
)

// Message is a recorded caller clip stored in a home's inbox.
type Message struct {
	ID          string
	Home        HomeNumber
	FromHome    *HomeNumber // nil when the caller's home is unknown/withheld
	StoragePath string
	Played      bool
	CreatedAt   time.Time
}

// Session is a member's live WebSocket connection. Presence ("who's home") is
// derived from sessions: a member is present iff at least one of their sessions
// has a recent heartbeat. ConnID is the stable per-connection identifier the
// WebSocket hub assigns; Home is captured so presence and the reaper stay
// scoped to a single home without a join.
type Session struct {
	ID              string
	Member          MemberID
	Home            HomeNumber
	ConnID          string
	ConnectedAt     time.Time
	LastHeartbeatAt time.Time
}

// LineState enumerates the five states of a home's single shared line.
type LineState string

const (
	// StateIdle means the line is free.
	StateIdle LineState = "Idle"
	// StateRinging means an inbound call is ringing this home.
	StateRinging LineState = "Ringing"
	// StateDialing means a member of this home is dialing out.
	StateDialing LineState = "Dialing"
	// StateActive means a call owns the line (possibly a party line).
	StateActive LineState = "Active"
	// StateBusy means a competing dial hit an already-owned line.
	StateBusy LineState = "Busy"
)

// Valid reports whether s is one of the five recognized line states.
func (s LineState) Valid() bool {
	switch s {
	case StateIdle, StateRinging, StateDialing, StateActive, StateBusy:
		return true
	default:
		return false
	}
}

// lineTransitions is the adjacency list of the call-state machine: for each
// state, the set of states it may legally move to. It mirrors the design's
// stateDiagram exactly:
//
//	Idle    -> Ringing (inbound call) | Dialing (member dials out)
//	Dialing -> Active (callee picks up) | Busy (callee line in use) | Idle (abort/no-answer)
//	Ringing -> Active (present member picks up) | Idle (caller hangs up / ring-out)
//	Active  -> Active (party-line join/drop) | Idle (last participant hangs up)
//	Busy    -> Idle (busy caller hangs up)
//
// The Active -> Active self-edge models a housemate joining or dropping a party
// line without leaving the Active state. Self-edges for the other states are
// NOT included: a transition is only a no-op where the machine explicitly
// allows it (party line), so re-entering Idle/Ringing/Dialing/Busy is rejected
// and a caller can detect an illegal repeat.
var lineTransitions = map[LineState]map[LineState]bool{
	StateIdle: {
		StateRinging: true,
		StateDialing: true,
	},
	StateDialing: {
		StateActive: true,
		StateBusy:   true,
		StateIdle:   true,
	},
	StateRinging: {
		StateActive: true,
		StateIdle:   true,
	},
	StateActive: {
		StateActive: true,
		StateIdle:   true,
	},
	StateBusy: {
		StateIdle: true,
	},
}

// CanTransition reports whether the line may legally move from its current
// state to next per the call-state machine. Both states must be recognized
// (Valid); an unknown state can never transition. This is the single source of
// truth the CallService consults before every state change so the machine can
// never enter an illegal edge.
func (s LineState) CanTransition(next LineState) bool {
	if !s.Valid() || !next.Valid() {
		return false
	}
	return lineTransitions[s][next]
}

// Line is the single shared telephony channel of a home.
type Line struct {
	Home      HomeNumber
	State     LineState
	PeerHome  *HomeNumber // the other end, nil when not connected
	RoomName  string      // LiveKit room, empty when idle/busy
	UpdatedAt time.Time
}

// SessionToken is the result of issuing an authenticated Home Session. It
// carries the plaintext opaque token returned to the browser EXACTLY ONCE at
// issue (the caller sets it as an httpOnly cookie) together with the session's
// absolute expiry. Only a SHA-256 hash of the token is ever persisted; the
// plaintext lives only in this value and is never stored or logged.
type SessionToken struct {
	Plaintext string
	ExpiresAt time.Time
}

// AuthSession is a resolved authenticated Home Session. AUTHENTICATION is
// scoped to Home — that is the subject the shared House Key logs into — and is
// the only field that grants access. MemberName is remembered, non-
// authenticating convenience data (it may be "" when the member has not yet
// provided a name): resolving returns it alongside the home so a reload can
// restore the typed name, but it never grants, widens, or gates access.
// ExpiresAt is the token's absolute expiry.
type AuthSession struct {
	Home       HomeNumber
	MemberName string
	ExpiresAt  time.Time
}
