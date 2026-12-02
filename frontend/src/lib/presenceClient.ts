/**
 * Presence WebSocket client. It opens the member's live session to the backend,
 * sends periodic HEARTBEAT frames so the member stays present, and surfaces the
 * WHOS_HOME roster the server pushes whenever the present set changes.
 *
 * The client is framework-agnostic and fully injectable (WebSocket constructor
 * and timer functions are parameters) so it can be unit-tested without a real
 * socket or wall-clock, and wrapped by a thin React hook for the UI.
 */

import {
  heartbeat,
  parseServerMessage,
  type ClientMsg,
  type MemberView,
  type ServerMsg,
} from "./wsMessages";

/** The subset of the WebSocket API the client depends on. The browser's global
 * WebSocket satisfies it; tests pass a fake. readyState mirrors the browser's
 * WebSocket.readyState so the client can refuse to send() on a socket that is
 * not OPEN (CONNECTING/CLOSING/CLOSED all throw if you send on them). */
export interface WebSocketLike {
  readonly readyState: number;
  send(data: string): void;
  close(code?: number, reason?: string): void;
  onopen: ((this: unknown, ev: unknown) => unknown) | null;
  onclose: ((this: unknown, ev: unknown) => unknown) | null;
  onerror: ((this: unknown, ev: unknown) => unknown) | null;
  onmessage: ((this: unknown, ev: { data: unknown }) => unknown) | null;
}

/** The numeric WebSocket.OPEN ready-state. Referenced as a plain constant so
 * the guard works under the WebSocketLike seam (where the global WebSocket may
 * not be the socket's constructor) and in non-DOM test environments. */
const WS_OPEN = 1;

export interface PresenceClientOptions {
  /** The member's home number — scopes the session to one home. */
  homeNumber: number;
  /** The member's id (from the identify step). */
  memberId: string;
  /** Called with the latest WHOS_HOME roster whenever it changes. */
  onWhosHome: (members: MemberView[]) => void;
  /** Optional: called for every decoded inbound server message (RING,
   * CALL_STATE, ON_THE_LINE, STOP_RING, ...). The same socket carries presence
   * and call signaling, so this lets the UI drive the mechanical bell and
   * call-state from the one live connection. WHOS_HOME is delivered here too in
   * addition to onWhosHome, so a single handler can own all inbound events. */
  onServerMessage?: (msg: ServerMsg) => void;
  /** Heartbeat cadence in ms. Defaults to 10s — comfortably inside the
   * backend's 30s presence timeout so a healthy connection never flaps. */
  heartbeatMs?: number;
  /** Factory for the socket. Defaults to the browser WebSocket. Injectable for
   * tests. */
  createSocket?: (url: string) => WebSocketLike;
  /** Timer injection for tests; default to the browser timers. */
  setIntervalFn?: (fn: () => void, ms: number) => number;
  clearIntervalFn?: (handle: number) => void;
  /** One-shot timer injection for the reconnect backoff; defaults to the
   * browser timers. Injectable so the reconnect logic is testable with fake
   * timers. */
  setTimeoutFn?: (fn: () => void, ms: number) => number;
  clearTimeoutFn?: (handle: number) => void;
}

/** The reconnect backoff floor and ceiling. The delay starts at the floor,
 * doubles on each consecutive failed attempt, and is capped at the ceiling; a
 * successful open resets it back to the floor. */
const RECONNECT_BASE_MS = 1_000;
const RECONNECT_MAX_MS = 15_000;

/** A running presence connection. send() pushes an outbound intent (DIAL /
 * PICKUP / HANGUP) over the same socket; close() tears it down (stops the
 * heartbeat and closes the socket). */
export interface PresenceClient {
  send(msg: ClientMsg): void;
  close(): void;
}

const DEFAULT_HEARTBEAT_MS = 10_000;

/** presenceWsUrl builds the backend WebSocket URL for a (home, member),
 * deriving ws/wss from the current page origin so dev (Vite proxy) and compose
 * (nginx) both work without configuration. */
export function presenceWsUrl(
  homeNumber: number,
  memberId: string,
  origin: { protocol: string; host: string } = window.location,
): string {
  const scheme = origin.protocol === "https:" ? "wss:" : "ws:";
  const params = new URLSearchParams({
    home: String(homeNumber),
    member: memberId,
  });
  return `${scheme}//${origin.host}/ws?${params.toString()}`;
}

/** connectPresence opens the presence socket and starts heartbeating. It
 * returns immediately with a handle; roster updates arrive via onWhosHome. The
 * first heartbeat is sent as soon as the socket opens, then on the interval. */
export function connectPresence(
  options: PresenceClientOptions,
): PresenceClient {
  const {
    homeNumber,
    memberId,
    onWhosHome,
    onServerMessage,
    heartbeatMs = DEFAULT_HEARTBEAT_MS,
    createSocket = (url) => new WebSocket(url) as unknown as WebSocketLike,
    setIntervalFn = (fn, ms) => window.setInterval(fn, ms) as unknown as number,
    clearIntervalFn = (handle) => window.clearInterval(handle),
    setTimeoutFn = (fn, ms) => window.setTimeout(fn, ms) as unknown as number,
    clearTimeoutFn = (handle) => window.clearTimeout(handle),
  } = options;

  const url = presenceWsUrl(homeNumber, memberId);

  // The live socket is rebuilt on reconnect, so it is a mutable reference, not
  // a const. closed latches true on an intentional close() so no reconnect ever
  // fires after teardown. backoffMs grows per failed attempt and resets to the
  // floor on a successful open.
  let socket: WebSocketLike = createSocket(url);
  let heartbeatTimer: number | null = null;
  let reconnectTimer: number | null = null;
  let closed = false;
  let backoffMs = RECONNECT_BASE_MS;

  // sendRaw guards every outbound frame on the socket being OPEN. A send on a
  // CONNECTING/CLOSING/CLOSED socket would throw "WebSocket is already in
  // closing or closed state"; dropping it silently is correct — the heartbeat
  // resumes on reopen and an intent on a dead socket is simply lost.
  const sendRaw = (data: string) => {
    if (socket.readyState !== WS_OPEN) {
      return;
    }
    socket.send(data);
  };

  const sendHeartbeat = () => {
    sendRaw(heartbeat());
  };

  const stopHeartbeat = () => {
    if (heartbeatTimer !== null) {
      clearIntervalFn(heartbeatTimer);
      heartbeatTimer = null;
    }
  };

  const cancelReconnect = () => {
    if (reconnectTimer !== null) {
      clearTimeoutFn(reconnectTimer);
      reconnectTimer = null;
    }
  };

  // scheduleReconnect arms a one-shot timer that rebuilds the socket with capped
  // exponential backoff. It is a no-op after an intentional close() and never
  // stacks a second pending timer. Each failed attempt doubles the delay up to
  // the ceiling; a successful open resets the floor (in onopen).
  const scheduleReconnect = () => {
    if (closed || reconnectTimer !== null) {
      return;
    }
    const delay = backoffMs;
    backoffMs = Math.min(backoffMs * 2, RECONNECT_MAX_MS);
    reconnectTimer = setTimeoutFn(() => {
      reconnectTimer = null;
      if (closed) {
        return;
      }
      socket = createSocket(url);
      wire(socket);
    }, delay);
  };

  // wire registers all handlers on a socket. It is called once for the initial
  // socket and again for every reconnect so a rebuilt socket behaves
  // identically. An UNEXPECTED close/error (not an intentional close()) resumes
  // the reconnect loop; an intentional close() has already latched `closed` and
  // cancelled any pending timer, so onclose becomes a no-op reconnect.
  const wire = (ws: WebSocketLike) => {
    ws.onopen = () => {
      if (closed) {
        return;
      }
      // A healthy open resets the backoff so the next unexpected drop starts
      // from the floor again.
      backoffMs = RECONNECT_BASE_MS;
      // Beat immediately so presence registers without waiting a full interval,
      // then keep the session alive on the cadence.
      sendHeartbeat();
      stopHeartbeat();
      heartbeatTimer = setIntervalFn(sendHeartbeat, heartbeatMs);
    };

    ws.onmessage = (ev) => {
      if (typeof ev.data !== "string") {
        return;
      }
      const msg = parseServerMessage(ev.data);
      if (!msg) {
        return;
      }
      if (msg.type === "WHOS_HOME") {
        onWhosHome(msg.members);
      }
      // Surface every decoded message (including WHOS_HOME) so a single handler
      // can own presence and call signaling off the one socket.
      onServerMessage?.(msg);
    };

    const onDrop = () => {
      stopHeartbeat();
      // Only reconnect when the drop was unexpected; an intentional close() has
      // latched `closed`, so this self-heals a transient failure or a slow
      // remote handshake without ever reconnecting after unmount.
      scheduleReconnect();
    };
    ws.onclose = onDrop;
    ws.onerror = onDrop;
  };

  wire(socket);

  return {
    send(msg: ClientMsg) {
      sendRaw(JSON.stringify(msg));
    },
    close() {
      closed = true;
      stopHeartbeat();
      cancelReconnect();
      try {
        socket.close();
      } catch {
        // Already closing/closed; nothing to do.
      }
    },
  };
}
