/**
 * Thin client for the Party Line backend HTTP API. The SPA and backend share an
 * origin (Vite proxy in dev, nginx in compose), so requests use relative /api
 * paths. The 8-character alphanumeric house key crosses the wire as a string;
 * grouped display (XXXX-XXXX) is a frontend-only concern handled in lib/format.
 */

/** CreatedHome is the one-time result of creating a home: its number plus the
 * plaintext key, which is surfaced exactly once and never returned again. */
export interface CreatedHome {
  homeNumber: number;
  key: string;
  /** The stored (trimmed) home name; "" for an unnamed home (PR-G7). */
  homeName?: string;
}

/** Session is the result of a successful login. homeName is the home's display
 * name for the header ("" or absent for an unnamed home, PR-G7). */
export interface Session {
  homeNumber: number;
  homeName?: string;
}

/** Member is the identity established by the "who are you?" step: a server
 * id plus the home-scoped freeform name. A returning (home, name) pair resolves
 * to the same id; members have no password. */
export interface Member {
  id: string;
  homeNumber: number;
  name: string;
}

/** ApiError carries the HTTP status so callers can distinguish failure modes
 * (e.g. 429 throttled, 404 not in service, 401 invalid key). */
export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

async function parseError(res: Response): Promise<never> {
  let message = `request failed (${res.status})`;
  try {
    const body = (await res.json()) as { error?: string };
    if (body?.error) {
      message = body.error;
    }
  } catch {
    // Non-JSON body (e.g. a 404 from the router); keep the default message.
  }
  throw new ApiError(res.status, message);
}

/** createHome asks the backend to create a home named `name` protected by the
 * member-chosen house `key` (canonical 8 hex characters). The backend assigns
 * a random Home Number, stores only the key's hash, and logs this browser in
 * (PR-G7). A bad name or key surfaces as an ApiError (400). */
export async function createHome(
  name: string,
  key: string,
): Promise<CreatedHome> {
  const res = await fetch("/api/homes", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name, key }),
  });
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as CreatedHome;
}

/** login authenticates with a home number and its 8-character alphanumeric
 * house key. The key is sent as a string; the backend normalizes grouping and
 * case. On failure it throws an ApiError whose status reflects the backend's
 * decision. */
export async function login(homeNumber: number, key: string): Promise<Session> {
  const res = await fetch("/api/login", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ homeNumber, key }),
  });
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as Session;
}

/** identifyMember establishes the caller's member identity in a home from a
 * freeform name (the "who are you?" step after login). A returning name maps
 * back to the same identity; an empty name is rejected by the backend (400) and
 * surfaces as an ApiError so the UI can re-prompt. */
export async function identifyMember(
  homeNumber: number,
  name: string,
): Promise<Member> {
  const res = await fetch("/api/members", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ homeNumber, name }),
  });
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as Member;
}

/** RestoredSession is the whoami result used on app load to restore state: the
 * authenticated home plus the name remembered on this browser's session (may be
 * "" when the member has not identified yet). Authentication is Home-scoped; the
 * member name is non-authenticating convenience data (Req 18.3, 18.4). */
export interface RestoredSession extends Session {
  memberName: string;
}

/** whoami restores the logged-in state from the session cookie (sent
 * automatically on this same-origin request). It resolves to the authenticated
 * home and remembered member name for a valid, unexpired, unrevoked session, and
 * throws an ApiError (status 401) when the browser is not logged in — the caller
 * treats that as "show the login screen" (Req 18.3, 18.4, 18.5). */
export async function whoami(): Promise<RestoredSession> {
  const res = await fetch("/api/session");
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as RestoredSession;
}

/** updateSessionName persists the remembered member name onto this browser's
 * session so a later reload restores it server-side; the localStorage copy
 * stays as a fast client cache. It never re-authenticates and only ever touches
 * the presenting session (Req 18.10). A 401 (session gone) surfaces as an
 * ApiError. */
export async function updateSessionName(name: string): Promise<void> {
  const res = await fetch("/api/session/name", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name }),
  });
  if (!res.ok) {
    return parseError(res);
  }
}

/** logout implements "Leave Home" (Req 18.6): it revokes ONLY this browser's
 * session server-side and clears its session cookie. It resolves on a 204 and
 * throws an ApiError on an unexpected failure. */
export async function logout(): Promise<void> {
  const res = await fetch("/api/logout", { method: "POST" });
  if (!res.ok) {
    return parseError(res);
  }
}

/** Contact is a single phonebook entry: a server id, the owning home, a display
 * name, and the dialable target Home Number. The phonebook is per-home, so
 * every contact's `homeNumber` is the owning home — dial-from-phonebook uses
 * `number` (the target). */
export interface Contact {
  id: string;
  homeNumber: number;
  name: string;
  number: number;
}

/** ContactInput is the editable shape a member supplies when saving a contact:
 * a freeform name and a 5-digit target Home Number. The backend rejects an
 * empty name and a target that is not a valid 5-digit Home Number (>= 10000). */
export interface ContactInput {
  name: string;
  number: number;
}

/** listContacts returns the owning home's phonebook. The backend scopes the
 * read to the home, so this never surfaces another home's contacts. */
export async function listContacts(homeNumber: number): Promise<Contact[]> {
  const res = await fetch(`/api/homes/${homeNumber}/phonebook`);
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as Contact[];
}

/** addContact saves a new contact to the owning home's phonebook. On a
 * validation failure (empty name / invalid number) the backend returns 400 and
 * this throws an ApiError the editor surfaces. */
export async function addContact(
  homeNumber: number,
  input: ContactInput,
): Promise<Contact> {
  const res = await fetch(`/api/homes/${homeNumber}/phonebook`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as Contact;
}

/** updateContact edits one of the owning home's contacts in place. A 404
 * (contact not found for this home) surfaces as an ApiError. */
export async function updateContact(
  homeNumber: number,
  id: string,
  input: ContactInput,
): Promise<Contact> {
  const res = await fetch(`/api/homes/${homeNumber}/phonebook/${id}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as Contact;
}

/** deleteContact removes one of the owning home's contacts. It resolves on a
 * 204 and throws an ApiError on failure (e.g. 404 for an unknown id). */
export async function deleteContact(
  homeNumber: number,
  id: string,
): Promise<void> {
  const res = await fetch(`/api/homes/${homeNumber}/phonebook/${id}`, {
    method: "DELETE",
  });
  if (!res.ok) {
    return parseError(res);
  }
}

/** RenamedHome is the home after a rename (PR-H4). The number never changes;
 * homeName is the stored (trimmed) name. */
export interface RenamedHome {
  homeNumber: number;
  homeName: string;
}

/** renameHome changes the home's display name (PR-H4). Every connected
 * browser of the home also receives HOME_UPDATED. A bad name surfaces as an
 * ApiError (400). */
export async function renameHome(
  homeNumber: number,
  name: string,
): Promise<RenamedHome> {
  const res = await fetch(`/api/homes/${homeNumber}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name }),
  });
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as RenamedHome;
}

/** rekeyHome replaces the house key (PR-H4). This browser stays logged in;
 * every other browser of the home is logged out. Resolves on 204. Failures
 * throw an ApiError: 400 bad new key, 401 wrong current key, 429 throttled. */
export async function rekeyHome(
  homeNumber: number,
  currentKey: string,
  newKey: string,
): Promise<void> {
  const res = await fetch(`/api/homes/${homeNumber}/rekey`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ currentKey, newKey }),
  });
  if (!res.ok) {
    return parseError(res);
  }
}

/** Greeting is the saved outgoing answering-machine recording of a home. The
 * audio lives on the storage volume; this metadata confirms the save and
 * records which audio type was stored. A home has exactly one active greeting;
 * saving a new one replaces the previous. */
export interface Greeting {
  id: string;
  homeNumber: number;
  contentType: string;
  createdAt: string;
}

/** saveGreeting uploads a recorded greeting clip for a home, replacing any
 * previous greeting. The clip is sent as the raw request body with its
 * MediaRecorder MIME type in Content-Type; the backend validates the type and
 * size and rejects an invalid upload (400). A too-large or non-audio clip
 * surfaces as an ApiError the recorder shows inline. */
export async function saveGreeting(
  homeNumber: number,
  clip: Blob,
): Promise<Greeting> {
  const res = await fetch(greetingPath(homeNumber), {
    method: "PUT",
    headers: { "Content-Type": clip.type || "application/octet-stream" },
    body: clip,
  });
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as Greeting;
}

/** greetingPath is the per-home greeting endpoint (PUT save, GET load,
 * DELETE reset). */
function greetingPath(homeNumber: number): string {
  return `/api/homes/${homeNumber}/greeting`;
}

/** StoredGreeting is a home's custom greeting as loaded for review (PR-H1):
 * the audio itself and when it was recorded (ISO 8601, or null when the
 * server sent no usable Last-Modified). */
export interface StoredGreeting {
  audio: Blob;
  recordedAt: string | null;
}

/** fetchGreeting loads the home's current custom greeting (PR-H1). It
 * resolves to the audio and its recorded time, or null on 404 (the home uses
 * the default greeting). Other failures throw an ApiError. */
export async function fetchGreeting(
  homeNumber: number,
): Promise<StoredGreeting | null> {
  const res = await fetch(greetingPath(homeNumber), { cache: "no-store" });
  if (res.status === 404) {
    return null;
  }
  if (!res.ok) {
    return parseError(res);
  }
  const lastModified = res.headers.get("Last-Modified");
  const when = lastModified ? new Date(lastModified) : null;
  return {
    audio: await res.blob(),
    recordedAt:
      when && !Number.isNaN(when.getTime()) ? when.toISOString() : null,
  };
}

/** deleteGreeting switches the home back to the default greeting (PR-H1).
 * Resolves on 204 (also when there was no custom greeting) and throws an
 * ApiError otherwise. */
export async function deleteGreeting(homeNumber: number): Promise<void> {
  const res = await fetch(greetingPath(homeNumber), { method: "DELETE" });
  if (!res.ok) {
    return parseError(res);
  }
}

/** Message is a recorded caller clip in a home's answering-machine inbox. The
 * audio lives on the storage volume and is streamed back by playMessageUrl;
 * fromHome is the caller's origin (null when unknown/withheld), and `played`
 * drives the per-message "new" styling and, in aggregate, the message-waiting
 * light (set while any message is unplayed). */
export interface Message {
  id: string;
  homeNumber: number;
  fromHome: number | null;
  played: boolean;
  createdAt: string;
}

/** listMessages returns the owning home's inbox newest-first (Req 15.1). The
 * backend scopes the read to the home, so this never surfaces another home's
 * messages. */
export async function listMessages(homeNumber: number): Promise<Message[]> {
  const res = await fetch(`/api/homes/${homeNumber}/messages`);
  if (!res.ok) {
    return parseError(res);
  }
  return (await res.json()) as Message[];
}

/** playMessageUrl is the endpoint that streams a message's recorded audio (Req
 * 15.2). Fetching it marks the message played server-side and recomputes the
 * message-waiting indicator, so the light clears once the last unplayed message
 * has been played (Req 15.5). It is returned as a URL so it can be fed straight
 * to an <audio> element's src. */
export function playMessageUrl(homeNumber: number, id: string): string {
  return `/api/homes/${homeNumber}/messages/${id}/audio`;
}

/** deleteMessage removes a message from the owning home's inbox (Req 15.3). It
 * resolves on a 204 and throws an ApiError on failure (e.g. 404 for an unknown
 * id). The backend recomputes the message-waiting indicator after the delete. */
export async function deleteMessage(
  homeNumber: number,
  id: string,
): Promise<void> {
  const res = await fetch(`/api/homes/${homeNumber}/messages/${id}`, {
    method: "DELETE",
  });
  if (!res.ok) {
    return parseError(res);
  }
}

/** voicemailPath builds a voicemail endpoint path for a token. The token is
 * base64url today, but it is encoded anyway so it can never alter the path. */
function voicemailPath(token: string, leaf: "greeting" | "message"): string {
  return `/api/voicemail/${encodeURIComponent(token)}/${leaf}`;
}

/** fetchVoicemailGreeting downloads the callee home's greeting with the
 * voicemail token from MACHINE_ANSWERED (PR-F6). It resolves to the audio
 * Blob, or null on 404 (unknown token, or the home has no greeting) so the
 * caller plays its default prompt. Other failures (410 expired or used, 5xx)
 * throw an ApiError. Fetching the greeting does not consume the token. */
export async function fetchVoicemailGreeting(
  token: string,
): Promise<Blob | null> {
  const res = await fetch(voicemailPath(token, "greeting"), {
    cache: "no-store",
  });
  if (res.status === 404) {
    return null;
  }
  if (!res.ok) {
    return parseError(res);
  }
  return await res.blob();
}

/** formatDurationHeader renders a recording length as the non-negative
 * decimal seconds X-Voicemail-Duration expects, or null when it is unusable
 * (the header is optional, so a bad measurement is simply not declared). */
function formatDurationHeader(seconds: number): string | null {
  if (!Number.isFinite(seconds) || seconds < 0) {
    return null;
  }
  return seconds.toFixed(2);
}

/** uploadVoicemail posts the caller's recorded message with the voicemail
 * token (PR-F6). The clip is the raw body with its MediaRecorder MIME type as
 * Content-Type; X-Voicemail-Duration declares its measured length. Resolves on
 * 201 and throws an ApiError otherwise (400 empty or bad duration, 404 unknown
 * token, 409 upload in progress, 410 expired or used, 413 too large or too
 * long, 415 not audio, 500 save failed and the token is still usable). */
export async function uploadVoicemail(
  token: string,
  clip: Blob,
  durationSeconds: number,
): Promise<void> {
  const headers: Record<string, string> = {
    "Content-Type": clip.type || "application/octet-stream",
  };
  const duration = formatDurationHeader(durationSeconds);
  if (duration !== null) {
    headers["X-Voicemail-Duration"] = duration;
  }
  const res = await fetch(voicemailPath(token, "message"), {
    method: "POST",
    headers,
    body: clip,
  });
  if (!res.ok) {
    return parseError(res);
  }
}
