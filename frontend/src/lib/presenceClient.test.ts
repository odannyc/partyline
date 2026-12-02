import { describe, expect, it, vi } from "vitest";
import {
  connectPresence,
  presenceWsUrl,
  type WebSocketLike,
} from "./presenceClient";

// fakeSocket is a controllable WebSocketLike: tests drive its lifecycle by
// invoking the handlers the client assigns (open/message/close) and inspect the
// frames it was asked to send.
// Numeric WebSocket ready states (CONNECTING=0, OPEN=1, CLOSING=2, CLOSED=3)
// mirrored so the fake can report them without the DOM global.
const WS_CONNECTING = 0;
const WS_OPEN = 1;
const WS_CLOSED = 3;

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  closed = false;
  // Starts CONNECTING; open() flips it OPEN, close()/server-close flip it
  // CLOSED. send() throws unless OPEN, mirroring the real WebSocket so the
  // readyState guard is actually exercised.
  readyState = WS_CONNECTING;
  onopen: ((this: unknown, ev: unknown) => unknown) | null = null;
  onclose: ((this: unknown, ev: unknown) => unknown) | null = null;
  onerror: ((this: unknown, ev: unknown) => unknown) | null = null;
  onmessage: ((this: unknown, ev: { data: unknown }) => unknown) | null = null;

  send(data: string): void {
    if (this.readyState !== WS_OPEN) {
      throw new Error("WebSocket is already in closing or closed state");
    }
    this.sent.push(data);
  }

  close(): void {
    this.readyState = WS_CLOSED;
    this.closed = true;
    this.onclose?.call(this, {});
  }

  // Test driver helpers.
  open(): void {
    this.readyState = WS_OPEN;
    this.onopen?.call(this, {});
  }

  // serverClose simulates the socket dropping from the far end (or failing to
  // open): it transitions to CLOSED and fires onclose WITHOUT the client having
  // called close(), so the reconnect path is exercised.
  serverClose(): void {
    this.readyState = WS_CLOSED;
    this.onclose?.call(this, {});
  }

  error(): void {
    this.readyState = WS_CLOSED;
    this.onerror?.call(this, {});
  }

  receive(data: unknown): void {
    this.onmessage?.call(this, { data });
  }
}

// fakeTimer captures the interval callback so tests can fire ticks
// deterministically without real time.
function fakeTimer() {
  let registered: (() => void) | null = null;
  let cleared = false;
  return {
    setIntervalFn: (fn: () => void) => {
      registered = fn;
      return 1;
    },
    clearIntervalFn: () => {
      cleared = true;
      registered = null;
    },
    tick: () => registered?.(),
    isCleared: () => cleared,
    isRegistered: () => registered !== null,
  };
}

// fakeTimeout captures the one-shot reconnect callback and the delay it was
// scheduled with, so tests can assert the backoff schedule and fire the
// reconnect deterministically. Supports a single pending timer at a time (the
// client never stacks reconnects), tracking cancellation.
function fakeTimeout() {
  let registered: (() => void) | null = null;
  let lastDelay: number | null = null;
  let cancelled = false;
  return {
    setTimeoutFn: (fn: () => void, ms: number) => {
      registered = fn;
      lastDelay = ms;
      cancelled = false;
      return 7;
    },
    clearTimeoutFn: () => {
      cancelled = true;
      registered = null;
    },
    fire: () => {
      const fn = registered;
      registered = null;
      fn?.();
    },
    lastDelay: () => lastDelay,
    isPending: () => registered !== null,
    isCancelled: () => cancelled,
  };
}

describe("presenceWsUrl", () => {
  // Table-driven (it.each): ws for http origins, wss for https, with the
  // (home, member) carried as query params.
  it.each([
    {
      name: "http origin uses ws",
      origin: { protocol: "http:", host: "localhost:5173" },
      want: "ws://localhost:5173/ws?home=10001&member=m-1",
    },
    {
      name: "https origin uses wss",
      origin: { protocol: "https:", host: "party.example" },
      want: "wss://party.example/ws?home=10002&member=m-2",
    },
  ])("builds $name", ({ origin, want }) => {
    const home = origin.protocol === "https:" ? 10002 : 10001;
    const member = origin.protocol === "https:" ? "m-2" : "m-1";
    expect(presenceWsUrl(home, member, origin)).toBe(want);
  });

  it("url-encodes the member id", () => {
    const url = presenceWsUrl(10001, "a b/c", {
      protocol: "http:",
      host: "localhost",
    });
    expect(url).toContain("member=a+b%2Fc");
  });
});

describe("connectPresence", () => {
  function setup() {
    const socket = new FakeSocket();
    const timer = fakeTimer();
    const timeout = fakeTimeout();
    const onWhosHome = vi.fn();
    const client = connectPresence({
      homeNumber: 10001,
      memberId: "m-1",
      onWhosHome,
      heartbeatMs: 1000,
      createSocket: () => socket,
      setIntervalFn: timer.setIntervalFn,
      clearIntervalFn: timer.clearIntervalFn,
      setTimeoutFn: timeout.setTimeoutFn,
      clearTimeoutFn: timeout.clearTimeoutFn,
    });
    return { socket, timer, timeout, onWhosHome, client };
  }

  // setupReconnect hands out a FRESH socket on each createSocket call (initial
  // connect + every reconnect) so the reconnect path can be driven end to end.
  function setupReconnect() {
    const sockets: FakeSocket[] = [];
    const timer = fakeTimer();
    const timeout = fakeTimeout();
    const onWhosHome = vi.fn();
    const client = connectPresence({
      homeNumber: 10001,
      memberId: "m-1",
      onWhosHome,
      heartbeatMs: 1000,
      createSocket: () => {
        const s = new FakeSocket();
        sockets.push(s);
        return s;
      },
      setIntervalFn: timer.setIntervalFn,
      clearIntervalFn: timer.clearIntervalFn,
      setTimeoutFn: timeout.setTimeoutFn,
      clearTimeoutFn: timeout.clearTimeoutFn,
    });
    return { sockets, timer, timeout, onWhosHome, client };
  }

  it("sends an immediate heartbeat on open, then on each interval tick", () => {
    const { socket, timer } = setup();

    // No frames before the socket opens.
    expect(socket.sent).toHaveLength(0);
    expect(timer.isRegistered()).toBe(false);

    socket.open();
    // Immediate beat on open, and the interval is now armed.
    expect(socket.sent.map((s) => JSON.parse(s))).toEqual([
      { type: "HEARTBEAT" },
    ]);
    expect(timer.isRegistered()).toBe(true);

    timer.tick();
    timer.tick();
    expect(socket.sent.map((s) => JSON.parse(s))).toEqual([
      { type: "HEARTBEAT" },
      { type: "HEARTBEAT" },
      { type: "HEARTBEAT" },
    ]);
  });

  it("surfaces WHOS_HOME rosters to the callback", () => {
    const { socket, onWhosHome } = setup();
    socket.open();

    socket.receive(
      JSON.stringify({
        type: "WHOS_HOME",
        members: [{ id: "m-1", name: "Alice" }],
      }),
    );

    expect(onWhosHome).toHaveBeenCalledTimes(1);
    expect(onWhosHome).toHaveBeenCalledWith([{ id: "m-1", name: "Alice" }]);
  });

  it("ignores frames it does not understand", () => {
    const { socket, onWhosHome } = setup();
    socket.open();

    socket.receive(JSON.stringify({ type: "RING", fromHome: 10002 }));
    socket.receive("not json");

    expect(onWhosHome).not.toHaveBeenCalled();
  });

  it("stops the heartbeat and closes the socket on close()", () => {
    const { socket, timer, client } = setup();
    socket.open();
    expect(timer.isRegistered()).toBe(true);

    client.close();

    expect(timer.isCleared()).toBe(true);
    expect(socket.closed).toBe(true);
  });

  it("stops the heartbeat when the socket closes from the server side", () => {
    const { socket, timer } = setup();
    socket.open();

    socket.serverClose();

    expect(timer.isCleared()).toBe(true);
  });

  it("drops a send() on a non-OPEN socket instead of throwing", () => {
    const { socket, client } = setup();
    // Socket is still CONNECTING (never opened): a real WebSocket would throw.
    expect(() => client.send({ type: "DIAL", targetHome: 10002 })).not.toThrow();
    expect(socket.sent).toHaveLength(0);

    // Same after it has closed.
    socket.open();
    socket.serverClose();
    expect(() => client.send({ type: "HANGUP" })).not.toThrow();
    // Only the open-time heartbeat was ever sent.
    expect(socket.sent.map((s) => JSON.parse(s))).toEqual([{ type: "HEARTBEAT" }]);
  });

  it("drops a heartbeat tick on a non-OPEN socket instead of throwing", () => {
    const { socket, timer } = setup();
    socket.open();
    expect(socket.sent).toHaveLength(1); // immediate heartbeat

    // The socket drops but the interval callback fires once more before the
    // timer is torn down: it must not throw and must not record a send.
    socket.readyState = WS_CLOSED;
    expect(() => timer.tick()).not.toThrow();
    expect(socket.sent).toHaveLength(1);
  });

  it("reconnects on an unexpected close and resumes heartbeats on reopen", () => {
    const { sockets, timer, timeout, client } = setupReconnect();
    const first = sockets[0];
    first.open();
    expect(first.sent.map((s) => JSON.parse(s))).toEqual([{ type: "HEARTBEAT" }]);

    // Unexpected drop: a reconnect is scheduled (not an intentional close()).
    first.serverClose();
    expect(timer.isCleared()).toBe(true); // heartbeat stopped
    expect(timeout.isPending()).toBe(true);
    expect(timeout.lastDelay()).toBe(1000); // backoff floor

    // Fire the reconnect: a fresh socket is built and wired.
    timeout.fire();
    expect(sockets).toHaveLength(2);
    const second = sockets[1];

    // On reopen the heartbeat resumes immediately.
    second.open();
    expect(second.sent.map((s) => JSON.parse(s))).toEqual([{ type: "HEARTBEAT" }]);

    // The reconnected socket carries sends and intents again.
    client.send({ type: "DIAL", targetHome: 10002 });
    expect(second.sent.map((s) => JSON.parse(s))).toEqual([
      { type: "HEARTBEAT" },
      { type: "DIAL", targetHome: 10002 },
    ]);
  });

  it("caps the backoff and resets it to the floor on a successful open", () => {
    const { sockets, timeout } = setupReconnect();

    // Each attempt fails to open (CONNECTING -> serverClose) so the backoff
    // keeps doubling: 1s, 2s, 4s, 8s, 15s (capped), 15s.
    const expected = [1000, 2000, 4000, 8000, 15000, 15000];
    let socketIdx = 0;
    for (const want of expected) {
      const s = sockets[socketIdx];
      s.serverClose();
      expect(timeout.lastDelay()).toBe(want);
      timeout.fire();
      socketIdx += 1;
    }

    // A successful open resets the floor: the next unexpected drop schedules 1s.
    const open = sockets[socketIdx];
    open.open();
    open.serverClose();
    expect(timeout.lastDelay()).toBe(1000);
  });

  it("does not reconnect on an intentional close() and cancels a pending reconnect", () => {
    const { sockets, timeout, client } = setupReconnect();
    const first = sockets[0];
    first.open();

    // An unexpected drop arms a reconnect...
    first.serverClose();
    expect(timeout.isPending()).toBe(true);

    // ...but close() cancels it and latches intentional-close so firing the
    // (now-cleared) timer would be a no-op and no new socket is ever built.
    client.close();
    expect(timeout.isCancelled()).toBe(true);
    expect(timeout.isPending()).toBe(false);

    timeout.fire(); // no-op: nothing registered
    expect(sockets).toHaveLength(1);
  });

  it("does not reconnect when the socket closes after an intentional close()", () => {
    const { sockets, timeout, client } = setupReconnect();
    const first = sockets[0];
    first.open();

    // close() closes the socket, which fires onclose; because close() latched
    // intentional-close first, that onclose must NOT schedule a reconnect.
    client.close();
    expect(first.closed).toBe(true);
    expect(timeout.isPending()).toBe(false);
    expect(sockets).toHaveLength(1);
  });
});
