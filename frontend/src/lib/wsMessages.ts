/**
 * WebSocket message codec shared with the Go backend. The `type` field is the
 * wire discriminator (see the design's ServerMsg / outbound intents). Only the
 * messages this slice needs are produced/consumed today — the outbound
 * HEARTBEAT and the inbound WHOS_HOME — but the union is declared in full so
 * later tasks (RING, CALL_STATE, ON_THE_LINE, JOIN_ROOM, MESSAGE_WAITING) slot
 * in without reshaping the envelope or the parser.
 */

/** A member as it appears on the wire: a stable id and the home-scoped display
 * name. The backend never sends the home number or last-seen metadata. */
export interface MemberView {
  id: string;
  name: string;
}

// --- Outbound intents (client -> server) ---

/** HEARTBEAT keeps the member present; the backend touches the session's
 * last-heartbeat on receipt. */
export interface HeartbeatMsg {
  type: "HEARTBEAT";
}

/** DIAL asks the backend to dial a target home. Sent by the shared handleDial
 * entry point (dial-from-dialpad and dial-from-phonebook both flow through it,
 * Req 6.4). The backend transitions this home to Dialing and the target to
 * Ringing, fanning RING out to the target's present members. */
export interface DialMsg {
  type: "DIAL";
  targetHome: number;
}

/** PICKUP answers (or joins) the call ringing/active on the member's own home.
 * The connection's identity supplies home + member, so no body is needed. */
export interface PickupMsg {
  type: "PICKUP";
}

/** HANGUP leaves the call on the member's own home. */
export interface HangupMsg {
  type: "HANGUP";
}

export type ClientMsg = HeartbeatMsg | DialMsg | PickupMsg | HangupMsg;

/** The five call-machine states, mirrored from the backend's LineState. */
export type CallStateValue = "Idle" | "Ringing" | "Dialing" | "Active" | "Busy";

// --- Inbound events (server -> client) ---

/** WHOS_HOME carries the current present-members roster for the member's home,
 * pushed whenever the present set changes. */
export interface WhosHomeMsg {
  type: "WHOS_HOME";
  members: MemberView[];
}

/** RING fires the mechanical bell: an inbound call is ringing this home.
 * fromHome identifies the caller so the UI can show who's calling; fromName is
 * the caller home's name for caller ID, absent for an unnamed home (PR-G7). */
export interface RingMsg {
  type: "RING";
  fromHome: number;
  fromName?: string;
}

/** STOP_RING silences the mechanical bell: the call was answered or the caller
 * hung up during ring. */
export interface StopRingMsg {
  type: "STOP_RING";
}

/** CALL_STATE pushes this home's current line state so the UI reflects the
 * dial/ring/pickup/hangup transitions. */
export interface CallStateMsg {
  type: "CALL_STATE";
  state: CallStateValue;
}

/** ON_THE_LINE carries the current "who's on the line" roster for this home. */
export interface OnTheLineMsg {
  type: "ON_THE_LINE";
  members: MemberView[];
}

/** JOIN_ROOM tells this browser to join the home's LiveKit room and publish its
 * mic. The backend sends it to the ONE connection whose member was admitted
 * (on pickup/party-line join), carrying the room name, that participant's
 * scoped access token, and the browser-facing LiveKit server URL to connect to
 * (PARTYLINE_LIVEKIT_PUBLIC_URL on the backend, PR-F4). The URL arrives at
 * runtime so one frontend build works in every environment. */
export interface JoinRoomMsg {
  type: "JOIN_ROOM";
  room: string;
  token: string;
  url: string;
}

/** MESSAGE_WAITING pushes a home's answering-machine message-waiting indicator
 * so the blinking message light reflects whether any unplayed message sits in
 * the inbox. It is set while at least one unplayed message remains (Req 15.4)
 * and cleared when none do (Req 15.5). */
export interface MessageWaitingMsg {
  type: "MESSAGE_WAITING";
  waiting: boolean;
}

/** PHONEBOOK_CHANGED is a payload-free live signal: a contact was added, edited,
 * or deleted for this home, so the client should re-fetch the home's contacts
 * via the existing REST endpoint (PR-D4). The socket is per-home, so the bare
 * tag is enough — the client already knows which home it is. */
export interface PhonebookChangedMsg {
  type: "PHONEBOOK_CHANGED";
}

/** MACHINE_ANSWERED tells the dialing member's browser that the callee's
 * answering machine picked up (PR-F6). The token authenticates the greeting
 * download and the message upload (GET/POST /api/voicemail/{token}/...);
 * toHome is the home the message is for; maxSeconds is the longest recording
 * the backend accepts; hasGreeting says whether to fetch the callee's greeting
 * or play a default prompt. Sent only to the dialing member's connection. */
export interface MachineAnsweredMsg {
  type: "MACHINE_ANSWERED";
  token: string;
  toHome: number;
  maxSeconds: number;
  hasGreeting: boolean;
}

/** HOME_UPDATED carries the home's new display name after a member renamed
 * it (PR-H4), so every browser of the home updates its header at once. */
export interface HomeUpdatedMsg {
  type: "HOME_UPDATED";
  homeName: string;
}

/** SESSION_REVOKED tells this browser its login session was revoked (PR-H4:
 * the house key was changed from another browser). The backend closes the
 * socket right after; the client drops its identity and returns to login. */
export interface SessionRevokedMsg {
  type: "SESSION_REVOKED";
  reason: string;
}

/** The full inbound union. The parser recognizes each tag so unknown/
 * not-yet-handled types are ignored rather than throwing, keeping old and new
 * clients forward-compatible. */
export type ServerMsg =
  | WhosHomeMsg
  | RingMsg
  | StopRingMsg
  | CallStateMsg
  | OnTheLineMsg
  | JoinRoomMsg
  | MessageWaitingMsg
  | PhonebookChangedMsg
  | MachineAnsweredMsg
  | HomeUpdatedMsg
  | SessionRevokedMsg;

/** parseServerMessage decodes a raw WebSocket text frame into a typed ServerMsg,
 * or null when the payload is malformed or carries a type this client does not
 * handle yet. Returning null (rather than throwing) lets the client skip frames
 * it doesn't understand without tearing down the connection. */
export function parseServerMessage(data: string): ServerMsg | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(data);
  } catch {
    return null;
  }
  if (typeof parsed !== "object" || parsed === null) {
    return null;
  }
  const msg = parsed as {
    type?: unknown;
    members?: unknown;
    fromHome?: unknown;
    fromName?: unknown;
    state?: unknown;
    room?: unknown;
    token?: unknown;
    url?: unknown;
    waiting?: unknown;
    toHome?: unknown;
    maxSeconds?: unknown;
    hasGreeting?: unknown;
    homeName?: unknown;
    reason?: unknown;
  };
  switch (msg.type) {
    case "WHOS_HOME":
      return { type: "WHOS_HOME", members: toMemberViews(msg.members) };
    case "RING":
      if (typeof msg.fromHome !== "number") {
        return null;
      }
      return typeof msg.fromName === "string" && msg.fromName !== ""
        ? { type: "RING", fromHome: msg.fromHome, fromName: msg.fromName }
        : { type: "RING", fromHome: msg.fromHome };
    case "STOP_RING":
      return { type: "STOP_RING" };
    case "CALL_STATE":
      return isCallState(msg.state)
        ? { type: "CALL_STATE", state: msg.state }
        : null;
    case "ON_THE_LINE":
      return { type: "ON_THE_LINE", members: toMemberViews(msg.members) };
    case "JOIN_ROOM":
      // room, token, and url must all be non-empty strings; a JOIN_ROOM
      // missing any of them can't drive a room join, so drop it rather than
      // attempting a bad connect.
      return isNonEmptyString(msg.room) &&
        isNonEmptyString(msg.token) &&
        isNonEmptyString(msg.url)
        ? { type: "JOIN_ROOM", room: msg.room, token: msg.token, url: msg.url }
        : null;
    case "MESSAGE_WAITING":
      return typeof msg.waiting === "boolean"
        ? { type: "MESSAGE_WAITING", waiting: msg.waiting }
        : null;
    case "PHONEBOOK_CHANGED":
      // Payload-free: the bare tag is the whole signal (re-fetch on receipt).
      return { type: "PHONEBOOK_CHANGED" };
    case "MACHINE_ANSWERED":
      // Strict: a frame without a usable token, a positive integer home and
      // max length, and a boolean greeting flag can't drive a voicemail, so
      // drop it rather than start a flow that would fail on upload.
      return isNonEmptyString(msg.token) &&
        isPositiveInteger(msg.toHome) &&
        isPositiveInteger(msg.maxSeconds) &&
        typeof msg.hasGreeting === "boolean"
        ? {
            type: "MACHINE_ANSWERED",
            token: msg.token,
            toHome: msg.toHome,
            maxSeconds: msg.maxSeconds,
            hasGreeting: msg.hasGreeting,
          }
        : null;
    case "HOME_UPDATED":
      return typeof msg.homeName === "string"
        ? { type: "HOME_UPDATED", homeName: msg.homeName }
        : null;
    case "SESSION_REVOKED":
      // The reason is informational; a revocation is honored even without one.
      return {
        type: "SESSION_REVOKED",
        reason: typeof msg.reason === "string" ? msg.reason : "",
      };
    default:
      return null;
  }
}

/** isCallState narrows an unknown value to one of the five valid line states so
 * a garbled CALL_STATE never drives the UI into an unknown state. */
function isCallState(value: unknown): value is CallStateValue {
  return (
    value === "Idle" ||
    value === "Ringing" ||
    value === "Dialing" ||
    value === "Active" ||
    value === "Busy"
  );
}

/** isNonEmptyString narrows an unknown wire field to a non-empty string. */
function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value !== "";
}

/** isPositiveInteger narrows an unknown wire field to an integer above zero. */
function isPositiveInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value > 0;
}

/** heartbeat builds the outbound HEARTBEAT frame as a JSON string. */
export function heartbeat(): string {
  const msg: HeartbeatMsg = { type: "HEARTBEAT" };
  return JSON.stringify(msg);
}

/** dial builds the outbound DIAL frame for a target home. */
export function dial(targetHome: number): string {
  const msg: DialMsg = { type: "DIAL", targetHome };
  return JSON.stringify(msg);
}

/** pickup builds the outbound PICKUP frame. */
export function pickup(): string {
  const msg: PickupMsg = { type: "PICKUP" };
  return JSON.stringify(msg);
}

/** hangup builds the outbound HANGUP frame. */
export function hangup(): string {
  const msg: HangupMsg = { type: "HANGUP" };
  return JSON.stringify(msg);
}

/** toMemberViews coerces an unknown JSON value into a clean MemberView[],
 * dropping anything that isn't a well-formed {id, name}. This guards the UI
 * against partial/garbled rosters. */
function toMemberViews(value: unknown): MemberView[] {
  if (!Array.isArray(value)) {
    return [];
  }
  const views: MemberView[] = [];
  for (const entry of value) {
    if (
      typeof entry === "object" &&
      entry !== null &&
      typeof (entry as MemberView).id === "string" &&
      typeof (entry as MemberView).name === "string"
    ) {
      views.push({
        id: (entry as MemberView).id,
        name: (entry as MemberView).name,
      });
    }
  }
  return views;
}
