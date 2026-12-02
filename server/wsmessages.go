package server

import (
	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// WebSocket message types. These string tags are the wire discriminator shared
// with the frontend codec (see design's ServerMsg/outbound intents). Only the
// messages this task needs are handled today (inbound HEARTBEAT, outbound
// WHOS_HOME); the rest are declared so the codec is extensible and later tasks
// (RING, CALL_STATE, ON_THE_LINE, JOIN_ROOM, MESSAGE_WAITING) slot in without
// reworking the envelope.
const (
	// Inbound (client -> server).
	msgTypeHeartbeat = "HEARTBEAT"
	msgTypeDial      = "DIAL"
	msgTypePickup    = "PICKUP"
	msgTypeHangup    = "HANGUP"

	// Outbound (server -> client).
	msgTypeWhosHome         = "WHOS_HOME"
	msgTypeRing             = "RING"
	msgTypeStopRing         = "STOP_RING"
	msgTypeCallState        = "CALL_STATE"
	msgTypeOnTheLine        = "ON_THE_LINE"
	msgTypeJoinRoom         = "JOIN_ROOM"
	msgTypeMessageWaiting   = "MESSAGE_WAITING"
	msgTypePhonebookChanged = "PHONEBOOK_CHANGED"
	msgTypeMachineAnswered  = "MACHINE_ANSWERED"
	msgTypeHomeUpdated      = "HOME_UPDATED"
	msgTypeSessionRevoked   = "SESSION_REVOKED"
)

// sessionRevokedReasonRekeyed is the SESSION_REVOKED reason sent when the
// house key was changed from another browser (PR-H4).
const sessionRevokedReasonRekeyed = "rekeyed"

// inboundEnvelope is the common shape of every client message: a type
// discriminator plus the raw body. Handlers switch on Type and decode the body
// into the concrete payload. Keeping the body as a trailing field lets the
// codec grow new message types without changing the envelope.
type inboundEnvelope struct {
	Type string `json:"type"`
}

// memberView is the public projection of a member on the wire: a stable id and
// the home-scoped display name (never the home number or last-seen metadata).
type memberView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// whosHomeMessage is broadcast to every present member whenever a home's
// present set changes. It carries the current "who's home" roster.
type whosHomeMessage struct {
	Type    string       `json:"type"`
	Members []memberView `json:"members"`
}

// newWhosHomeMessage builds the WHOS_HOME payload from the domain member list,
// projecting each member to its public wire view. A nil/empty list renders as
// an empty members array (not null) so the client can rely on a stable shape.
func newWhosHomeMessage(members []models.Member) whosHomeMessage {
	return whosHomeMessage{Type: msgTypeWhosHome, Members: toMemberViews(members)}
}

// dialBody is the payload of an inbound DIAL intent: the home the member wants
// to reach. PICKUP and HANGUP carry no body (the connection's identity supplies
// the home + member), so they decode from the bare envelope.
type dialBody struct {
	TargetHome int `json:"targetHome"`
}

// ringMessage tells a callee's browsers to ring the mechanical bell, carrying
// the caller's home so the UI can show who's calling. FromName is the caller
// home's display name (PR-G7), omitted for an unnamed home so the UI shows the
// number alone.
type ringMessage struct {
	Type     string `json:"type"`
	FromHome int    `json:"fromHome"`
	FromName string `json:"fromName,omitempty"`
}

// stopRingMessage tells a callee's browsers to silence the mechanical bell (the
// call was answered or the caller hung up during ring).
type stopRingMessage struct {
	Type string `json:"type"`
}

// callStateMessage pushes a home's current line state to its members so their
// UI reflects the transition.
type callStateMessage struct {
	Type  string `json:"type"`
	State string `json:"state"`
}

// onTheLineMessage carries the current "who's on the line" roster for a home.
type onTheLineMessage struct {
	Type    string       `json:"type"`
	Members []memberView `json:"members"`
}

// joinRoomMessage tells a single participant's browser to join the LiveKit room
// and publish its mic. Room is the LiveKit room name and Token is the scoped
// per-participant access token minted by the backend for exactly that room and
// identity. URL is the browser-facing LiveKit server URL
// (PARTYLINE_LIVEKIT_PUBLIC_URL, PR-F4): the browser connects there, so the
// frontend build carries no environment-specific LiveKit address. It is
// delivered only to the one connection whose identity matches, so a token for
// one home's line never reaches another participant.
type joinRoomMessage struct {
	Type  string `json:"type"`
	Room  string `json:"room"`
	Token string `json:"token"`
	URL   string `json:"url"`
}

// newJoinRoomMessage builds a JOIN_ROOM payload carrying the room, the
// participant's scoped access token, and the LiveKit URL the browser joins.
func newJoinRoomMessage(room, token, url string) joinRoomMessage {
	return joinRoomMessage{Type: msgTypeJoinRoom, Room: room, Token: token, URL: url}
}

// newRingMessage builds a RING payload from the caller's home and name.
func newRingMessage(fromHome models.HomeNumber, fromName string) ringMessage {
	return ringMessage{Type: msgTypeRing, FromHome: int(fromHome), FromName: fromName}
}

// newStopRingMessage builds the bell-silence payload (a RING with an empty/zero
// caller is reused as the stop signal on the wire via a distinct STOP_RING tag).
func newStopRingMessage() stopRingMessage {
	return stopRingMessage{Type: msgTypeStopRing}
}

// newCallStateMessage builds a CALL_STATE payload from a line state.
func newCallStateMessage(state models.LineState) callStateMessage {
	return callStateMessage{Type: msgTypeCallState, State: string(state)}
}

// newOnTheLineMessage builds an ON_THE_LINE payload from the on-the-line roster.
func newOnTheLineMessage(members []models.Member) onTheLineMessage {
	return onTheLineMessage{Type: msgTypeOnTheLine, Members: toMemberViews(members)}
}

// messageWaitingMessage pushes a home's answering-machine message-waiting
// indicator to its members so the blinking message light reflects whether any
// unplayed message sits in the inbox.
type messageWaitingMessage struct {
	Type    string `json:"type"`
	Waiting bool   `json:"waiting"`
}

// newMessageWaitingMessage builds a MESSAGE_WAITING payload from the current
// indicator state.
func newMessageWaitingMessage(waiting bool) messageWaitingMessage {
	return messageWaitingMessage{Type: msgTypeMessageWaiting, Waiting: waiting}
}

// machineAnsweredMessage tells the dialing member's browser that the callee's
// answering machine picked up (PR-F6). Token authenticates
// GET /api/voicemail/{token}/greeting and POST /api/voicemail/{token}/message;
// ToHome is the callee home the message is for; MaxSeconds is the longest
// recording accepted; HasGreeting says whether to fetch the greeting or play a
// default prompt. It is delivered only to the dialing member's connection.
type machineAnsweredMessage struct {
	Type        string `json:"type"`
	Token       string `json:"token"`
	ToHome      int    `json:"toHome"`
	MaxSeconds  int    `json:"maxSeconds"`
	HasGreeting bool   `json:"hasGreeting"`
}

// newMachineAnsweredMessage builds a MACHINE_ANSWERED payload from the
// voicemail offer.
func newMachineAnsweredMessage(offer services.VoicemailOffer) machineAnsweredMessage {
	return machineAnsweredMessage{
		Type:        msgTypeMachineAnswered,
		Token:       offer.Token,
		ToHome:      int(offer.CalleeHome),
		MaxSeconds:  offer.MaxSeconds,
		HasGreeting: offer.HasGreeting,
	}
}

// phonebookChangedMessage is a payload-free signal pushed to a home's members
// whenever its phonebook changes (a contact added, edited, or deleted). The
// socket is already per-home so the bare tag is enough: the client knows which
// home it is and re-fetches that home's contacts via the existing REST endpoint
// on receipt (signal + re-fetch, not pushing the list over the socket). It
// mirrors STOP_RING as the no-payload example.
type phonebookChangedMessage struct {
	Type string `json:"type"`
}

// newPhonebookChangedMessage builds the payload-free PHONEBOOK_CHANGED signal.
func newPhonebookChangedMessage() phonebookChangedMessage {
	return phonebookChangedMessage{Type: msgTypePhonebookChanged}
}

// homeUpdatedMessage tells a home's browsers its display name changed (PR-H4)
// so every header updates without a reload.
type homeUpdatedMessage struct {
	Type     string `json:"type"`
	HomeName string `json:"homeName"`
}

// newHomeUpdatedMessage builds a HOME_UPDATED payload.
func newHomeUpdatedMessage(homeName string) homeUpdatedMessage {
	return homeUpdatedMessage{Type: msgTypeHomeUpdated, HomeName: homeName}
}

// sessionRevokedMessage tells a browser its login session was revoked (PR-H4:
// the house key changed elsewhere). The hub closes the socket right after.
type sessionRevokedMessage struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

// newSessionRevokedMessage builds a SESSION_REVOKED payload.
func newSessionRevokedMessage(reason string) sessionRevokedMessage {
	return sessionRevokedMessage{Type: msgTypeSessionRevoked, Reason: reason}
}

// toMemberViews projects a domain member list to the public wire views. A
// nil/empty list renders as an empty slice (not null) so the client sees a
// stable shape.
func toMemberViews(members []models.Member) []memberView {
	views := make([]memberView, 0, len(members))
	for _, m := range members {
		views = append(views, memberView{ID: string(m.ID), Name: m.Name})
	}
	return views
}
