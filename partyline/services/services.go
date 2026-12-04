// Package services holds the business-logic implementations for Party Line:
// HomeService, PresenceService, CallService, and MachineService. Services
// orchestrate domain operations and depend ONLY on the partyline/store
// interfaces and partyline/models — never on the server package or any HTTP
// framework. Dependencies point inward (server -> services -> store), and the
// concrete store + adapters are injected from cmd/server/main.go.
//
// At this scaffold stage the method bodies are intentionally unimplemented;
// subsequent tasks fill them in. The interfaces mirror the design document so
// the HTTP layer and tests can compile against a stable contract.
package services

import (
	"context"
	"errors"
	"io"

	"github.com/odannyc/partyline/partyline/models"
)

// Login failure modes. These are sentinel errors so the HTTP layer and tests
// can match on them with errors.Is and translate them to the right status
// codes (throttled -> 429, number-not-in-service -> 404, invalid key -> 401)
// without depending on error-string formatting.
var (
	// ErrThrottled is returned when a home's per-home login attempt budget is
	// exceeded; it is reported BEFORE any key verification work is done.
	ErrThrottled = errors.New("partyline/services: too many login attempts, slow down")
	// ErrNumberNotInService is returned when the home number does not map to an
	// existing home.
	ErrNumberNotInService = errors.New("partyline/services: number not in service")
	// ErrInvalidKey is returned when the provided house key does not verify
	// against the stored hash.
	ErrInvalidKey = errors.New("partyline/services: invalid house key")
)

// Home-creation failure modes.
var (
	// ErrHomeNumberUnavailable is returned by CreateHome when the bounded
	// random-allocation retry loop exhausts its attempts without finding a free
	// Home Number (PR-2). In practice this only happens if the number space is
	// effectively full; it lets the server surface a retryable failure rather
	// than spinning forever.
	ErrHomeNumberUnavailable = errors.New("partyline/services: could not allocate a free home number")
	// ErrInvalidHomeName is returned by CreateHome when a supplied home name is
	// longer than models.MaxHomeNameLen characters after trimming (PR-G7). The
	// HTTP layer translates it to 400.
	ErrInvalidHomeName = errors.New("partyline/services: home name must be 1-50 characters")
	// ErrInvalidHouseKey is returned by CreateHome when a supplied house key
	// does not normalize to 8 hexadecimal characters (PR-G7). The HTTP layer
	// translates it to 400.
	ErrInvalidHouseKey = errors.New("partyline/services: house key must be 8 hexadecimal characters")
)

// Member identity failure modes.
var (
	// ErrEmptyName is returned by IdentifyMember when the provided name is
	// empty (or only whitespace). The HTTP layer translates it to a prompt for
	// a non-empty name; members have no password, so a name is the sole
	// identity input and must be present.
	ErrEmptyName = errors.New("partyline/services: a name is required")
	// ErrNameTooLong is returned by IdentifyMember when the provided name, after
	// trimming, exceeds models.MaxMemberNameLen characters (PR-7). The HTTP
	// layer translates it to a 400 asking for a shorter name so the caller can
	// surface the 1..100 bound.
	ErrNameTooLong = errors.New("partyline/services: name is too long")
)

// Phonebook failure modes. These let the HTTP layer map phonebook errors to
// status codes (invalid number / empty name -> 400, contact not found -> 404)
// without matching on error strings.
var (
	// ErrInvalidContactNumber is returned when a saved contact's target is not
	// a valid 5-digit Home Number (>= 10000). This enforces Requirement 6.6.
	ErrInvalidContactNumber = errors.New("partyline/services: contact number must be a valid 5-digit home number")
	// ErrContactNotFound is returned when editing or deleting a contact id that
	// does not belong to the owning home. Scoping edits/deletes to the owning
	// home keeps the phonebook per-home (Req 6.5): a home can never mutate
	// another home's contacts.
	ErrContactNotFound = errors.New("partyline/services: contact not found")
)

// Answering-machine failure modes. These let the server layer map machine
// errors to status codes (invalid greeting upload -> 400) without matching on
// error strings.
var (
	// ErrInvalidGreeting is returned by SaveGreeting when an uploaded greeting
	// fails type or size validation (Req 13.4): a non-audio content type, an
	// empty clip, or a clip larger than models.MaxGreetingBytes. Nothing is
	// written to the storage volume or the greeting store when it is returned.
	ErrInvalidGreeting = errors.New("partyline/services: greeting must be an audio clip within the size limit")
	// ErrMessageNotFound is returned by PlayMessage/DeleteMessage when the id
	// does not belong to the home. Scoping play/delete to the owning home keeps
	// the inbox per-home (Req 15.1–15.3): a home can never reach another home's
	// messages. The server layer translates it to 404.
	ErrMessageNotFound = errors.New("partyline/services: message not found")
)

// Session-auth failure modes.
var (
	// ErrSessionInvalid is returned by ResolveSession / UpdateSessionName when
	// a presented token is unknown, revoked, expired, or empty. The service
	// fails CLOSED: any token that does not resolve to a stored, unexpired,
	// unrevoked session yields this sentinel so the server layer can translate
	// it to 401 without matching on error strings (Req 18.5).
	ErrSessionInvalid = errors.New("partyline/services: session invalid or expired")
	// ErrMemberNotInHome is returned by PresenceService.Join when the member id
	// is not a member of the session's home, so one home's session can never
	// mark a member present (or show it in "who's home") elsewhere (PR-4).
	ErrMemberNotInHome = errors.New("partyline/services: member does not belong to this home")
)

// CreatedHome is returned once when a home is created: the plaintext key is
// surfaced exactly here and never again.
type CreatedHome struct {
	Number models.HomeNumber
	Name   string // normalized display name; "" for an unnamed home
	Key    string // plaintext 8-char alphanumeric house key, shown once
}

// Session represents an authenticated login to a home. HomeName is the home's
// display name ("" for an unnamed home, PR-G7).
type Session struct {
	Home     models.HomeNumber
	HomeName string
}

// CallView is the projection of a home's line returned to callers of the call
// service, including the live "who's on the line" set.
type CallView struct {
	Home      models.HomeNumber
	State     models.LineState
	OnTheLine []models.Member
}

// ConnID identifies a single live WebSocket connection.
type ConnID string

// HomeService owns the home registry, house-key lifecycle, login (with
// per-home rate limiting), member identity, and the per-home phonebook. Every
// phonebook method is scoped to the owning home: contacts are never exposed as
// a global directory.
type HomeService interface {
	// CreateHome registers a new home with a random Home Number and returns the
	// plaintext key ONCE (PR-G7). name is the optional display name: "" (after
	// trimming) creates an unnamed home, otherwise it must be 1..50 characters
	// (ErrInvalidHomeName). key is the optional member-chosen house key: ""
	// generates one, otherwise it must normalize to 8 hex characters
	// (ErrInvalidHouseKey). Only the key's hash is stored. ip is the client IP;
	// each IP has its own create-home budget (ErrThrottled once spent).
	CreateHome(ctx context.Context, name string, key models.HouseKey, ip string) (CreatedHome, error)
	// HomeName returns the display name of home ("" for an unnamed home), or
	// ErrNumberNotInService when the home does not exist.
	HomeName(ctx context.Context, home models.HomeNumber) (string, error)
	Login(ctx context.Context, home models.HomeNumber, key models.HouseKey, ip string) (Session, error)
	// RenameHome sets home's display name and returns the normalized name
	// (PR-H4). The name must be 1..50 characters after trimming
	// (ErrInvalidHomeName); an unknown home is ErrNumberNotInService. The home
	// number never changes.
	RenameHome(ctx context.Context, home models.HomeNumber, name string) (string, error)
	// RekeyHome replaces home's house key (PR-H4). newKey must normalize to 8
	// hex characters (ErrInvalidHouseKey, checked first). currentKey is then
	// verified like a login, through the same per-IP limiter (ErrThrottled,
	// ErrInvalidKey). On success only the new key's hash is stored and every
	// other login session of the home is revoked in the same transaction; the
	// session presenting keepSessionToken stays valid. A new key equal to the
	// current one is allowed (it still logs the other browsers out).
	RekeyHome(ctx context.Context, home models.HomeNumber, currentKey, newKey models.HouseKey, keepSessionToken string, ip string) error
	IdentifyMember(ctx context.Context, home models.HomeNumber, name string) (models.Member, error)

	// AddContact saves a contact (name + target Home Number) to home's own
	// phonebook. It rejects an empty name (ErrEmptyName) and a target that is
	// not a valid 5-digit Home Number (ErrInvalidContactNumber, Req 6.6).
	AddContact(ctx context.Context, home models.HomeNumber, name string, number models.HomeNumber) (models.Contact, error)
	// ListContacts returns home's own phonebook contacts (Req 6.2, 6.5).
	ListContacts(ctx context.Context, home models.HomeNumber) ([]models.Contact, error)
	// UpdateContact edits one of home's own contacts in place (Req 6.3). It
	// applies the same name/number validation as AddContact and returns
	// ErrContactNotFound when the id does not belong to home.
	UpdateContact(ctx context.Context, home models.HomeNumber, id string, name string, number models.HomeNumber) (models.Contact, error)
	// DeleteContact removes one of home's own contacts (Req 6.3). It returns
	// ErrContactNotFound when the id does not belong to home.
	DeleteContact(ctx context.Context, home models.HomeNumber, id string) error
}

// PresenceService tracks which members are present in each home via live
// sessions driven by WebSocket connects, heartbeats, and disconnects.
type PresenceService interface {
	Join(ctx context.Context, home models.HomeNumber, member models.MemberID, conn ConnID) error
	Heartbeat(ctx context.Context, conn ConnID) error
	Leave(ctx context.Context, conn ConnID) error
	WhosHome(ctx context.Context, home models.HomeNumber) ([]models.Member, error)
}

// CallService owns the per-home line and drives the five-state call machine,
// enforcing the single-line, party-line, and busy rules.
type CallService interface {
	Dial(ctx context.Context, from models.HomeNumber, member models.MemberID, to models.HomeNumber) (CallView, error)
	Pickup(ctx context.Context, home models.HomeNumber, member models.MemberID) (CallView, error)
	Hangup(ctx context.Context, home models.HomeNumber, member models.MemberID) (CallView, error)
	OnRingTimeout(ctx context.Context, home models.HomeNumber) error
	LineState(ctx context.Context, home models.HomeNumber) (models.LineState, error)
	// MemberDisconnected treats a dropped presence connection (refresh, closed
	// tab, reaped session) as a hangup, but ONLY for a member who is on the
	// line (an Active participant or the dialing caller). A member who is
	// merely present, e.g. in a home that is being rung, is a no-op, so closing
	// a tab never cancels an incoming ring (PR-E6).
	MemberDisconnected(ctx context.Context, home models.HomeNumber, member models.MemberID) error
	// Snapshot returns a home's current line state and on-the-line roster. The
	// hub sends it to a freshly opened connection so a refreshed page starts
	// from the backend's real state instead of assuming Idle (PR-E6).
	Snapshot(ctx context.Context, home models.HomeNumber) (CallView, error)
}

// MachineService is the household answering machine: greeting, message
// capture, and inbox management.
type MachineService interface {
	// SaveGreeting validates (type + size) and stores a browser-recorded
	// greeting clip for home, replacing any previous greeting so a home keeps
	// exactly one active greeting. contentType is the MediaRecorder MIME type
	// (e.g. "audio/webm;codecs=opus"); an unsupported type or an empty/oversize
	// clip is rejected with ErrInvalidGreeting before anything is persisted.
	SaveGreeting(ctx context.Context, home models.HomeNumber, contentType string, audio io.Reader) (models.Greeting, error)
	// OpenGreeting returns home's custom greeting metadata (content type,
	// recorded time) and its audio so a member can review it (PR-H1). A home
	// on the default greeting -> ErrNoGreeting. The caller MUST close the
	// reader.
	OpenGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, io.ReadCloser, error)
	// DeleteGreeting removes home's custom greeting (row and audio file) so
	// callers hear the default prompt (PR-H1). Idempotent: nil when the home
	// already uses the default.
	DeleteGreeting(ctx context.Context, home models.HomeNumber) error
	// StartVoicemail engages the answering machine for a call to callee that
	// rang out (Req 14.1, PR-F6): it mints a single-use voicemail token bound
	// to (callee, caller home, caller member) that expires after
	// VoicemailTokenTTL, and returns the offer the caller's browser needs
	// (token, max length, whether a greeting exists). Nothing is recorded
	// server-side; the caller's browser records and uploads the message.
	StartVoicemail(ctx context.Context, callee, callerHome models.HomeNumber, callerMember models.MemberID) (VoicemailOffer, error)
	// VoicemailGreeting streams the callee's greeting for a valid voicemail
	// token with its content type, without consuming the token. Unknown token
	// -> ErrVoicemailNotFound; expired or used -> ErrVoicemailGone; no greeting
	// -> ErrNoGreeting. The caller MUST close the reader.
	VoicemailGreeting(ctx context.Context, token string) (io.ReadCloser, string, error)
	// LeaveVoicemail validates and stores the caller's recorded message for a
	// valid voicemail token, writes EXACTLY ONE inbox Message for the callee
	// home (FromHome = caller home), marks the token used, and sets the
	// message-waiting indicator (Req 14.4, 14.5). A replayed, expired, or
	// unknown token writes nothing. A failed save leaves the token usable.
	LeaveVoicemail(ctx context.Context, token string, upload VoicemailUpload) (models.Message, error)
	// ListMessages returns home's inbox newest-first (Req 15.1). Any present
	// member may list; the store scopes the read to the home so one home never
	// sees another's messages.
	ListMessages(ctx context.Context, home models.HomeNumber) ([]models.Message, error)
	// PlayMessage streams back a message's recorded audio for playback (Req
	// 15.2). It marks the message played and recomputes the message-waiting
	// indicator — once every message is played the indicator clears (Req 15.5).
	// It returns ErrMessageNotFound when the id does not belong to home. The
	// caller owns the returned reader and MUST close it.
	PlayMessage(ctx context.Context, home models.HomeNumber, id string) (io.ReadCloser, error)
	// DeleteMessage removes a message from home's inbox (Req 15.3) and
	// recomputes the message-waiting indicator — deleting the last unplayed
	// message clears it (Req 15.5). It returns ErrMessageNotFound when the id
	// does not belong to home.
	DeleteMessage(ctx context.Context, home models.HomeNumber, id string) error
}

// AuthService owns the authenticated Home Session that survives a browser
// reload (Requirement 18). It sits alongside HomeService: HomeService.Login
// still verifies the House Key (with rate limiting); on success the server asks
// AuthService to issue a Session token for the authenticated Home.
//
// AUTHENTICATION is scoped to a Home (not a Member) per the shared House Key
// model. The member name carried on a session is remembered, non-
// authenticating convenience data so a reload restores the typed name without
// re-entering it; it never grants, widens, or gates access.
type AuthService interface {
	// IssueSession mints a new cryptographically random opaque token bound to
	// home, persists ONLY its SHA-256 hash (with an absolute expiry) plus the
	// remembered member name ("" when not yet known), and returns the plaintext
	// token EXACTLY ONCE (the caller sets it as an httpOnly cookie). The
	// plaintext is never persisted or logged. Each call mints an INDEPENDENT
	// session, so two browsers on the same home hold two separate sessions
	// (Req 18.1, 18.2, 18.9).
	IssueSession(ctx context.Context, home models.HomeNumber, memberName string) (models.SessionToken, error)
	// ResolveSession validates a presented token against the stored hash and
	// absolute expiry, returning the authenticated home AND the name remembered
	// on that session (if any). It fails CLOSED: an unknown, revoked, expired,
	// or empty token yields ErrSessionInvalid. An expired row is cleaned up
	// opportunistically before the invalid error is returned (Req 18.3, 18.5).
	ResolveSession(ctx context.Context, token string) (models.AuthSession, error)
	// UpdateSessionName updates the remembered member name on the session for a
	// presented token, affecting that session ONLY (no re-authentication, no
	// effect on other sessions of the same home). An unknown/expired/empty
	// token yields ErrSessionInvalid (Req 18.10).
	UpdateSessionName(ctx context.Context, token string, memberName string) error
	// RevokeSession deletes the session for a presented token (Leave Home /
	// logout), affecting that one session only and leaving every other session
	// of the same home untouched. Revoking an unknown/empty token is a no-op
	// (idempotent) (Req 18.6, 18.9).
	RevokeSession(ctx context.Context, token string) error
}
