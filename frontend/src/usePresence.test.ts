import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MemberView, ServerMsg } from "./lib/wsMessages";
import {
  AudioJoinError,
  type AudioErrorKind,
  type LiveKitRoomClient,
} from "./lib/liveKitRoom";

// Mock the presence client so the test drives the hook by feeding decoded
// ServerMsg frames into the captured onServerMessage callback — no real socket.
// This lets us assert the LiveKit join/leave orchestration the hook wires to
// JOIN_ROOM and the Active -> not-Active edge, as well as the live roster
// updates the hook derives from WHOS_HOME / ON_THE_LINE.
const captured: {
  onServerMessage?: (msg: ServerMsg) => void;
  onWhosHome?: (members: MemberView[]) => void;
  closed: boolean;
} = { closed: false };

vi.mock("./lib/presenceClient", () => ({
  connectPresence: (opts: {
    onServerMessage?: (msg: ServerMsg) => void;
    onWhosHome?: (members: MemberView[]) => void;
  }) => {
    captured.onServerMessage = opts.onServerMessage;
    captured.onWhosHome = opts.onWhosHome;
    captured.closed = false;
    return {
      send: vi.fn(),
      close: () => {
        captured.closed = true;
      },
    };
  },
}));

// Import after the mock is registered.
import { usePresence, type RoomClientCallbacks } from "./usePresence";

/** A fake LiveKit room client recording join/leave so the test asserts the hook
 * joined on JOIN_ROOM and left when the line stopped being Active. */
function fakeRoomClient(): LiveKitRoomClient & {
  joins: Array<{ room: string; token: string; url: string }>;
  leaves: number;
  startAudioCalls: number;
} {
  const joins: Array<{ room: string; token: string; url: string }> = [];
  let leaves = 0;
  let startAudioCalls = 0;
  let current: string | null = null;
  return {
    joins,
    get leaves() {
      return leaves;
    },
    get startAudioCalls() {
      return startAudioCalls;
    },
    startAudio: async () => {
      startAudioCalls += 1;
    },
    join: async (room: string, token: string, url: string) => {
      joins.push({ room, token, url });
      current = room;
    },
    leave: async () => {
      leaves += 1;
      current = null;
    },
    currentRoom: () => current,
  };
}

/** The browser-facing LiveKit URL a JOIN_ROOM carries (PR-F4). */
const LK_URL = "wss://partyline.livekit.cloud";

function feed(msg: ServerMsg): void {
  act(() => {
    captured.onServerMessage?.(msg);
  });
}

/** Drive a WHOS_HOME roster the way the real client does: the presence socket
 * delivers it via the dedicated onWhosHome callback. */
function feedWhosHome(members: MemberView[]): void {
  act(() => {
    captured.onWhosHome?.(members);
  });
}

describe("usePresence LiveKit wiring", () => {
  beforeEach(() => {
    captured.onServerMessage = undefined;
    captured.onWhosHome = undefined;
    captured.closed = false;
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  it("joins the LiveKit room with the room, token, and url from JOIN_ROOM", () => {
    const room = fakeRoomClient();
    renderHook(() => usePresence(10001, "m-1", {}, () => room));

    feed({
      type: "JOIN_ROOM",
      room: "home-10001",
      token: "tok-abc",
      url: LK_URL,
    });

    expect(room.joins).toEqual([
      { room: "home-10001", token: "tok-abc", url: LK_URL },
    ]);
  });

  it("tracks CALL_STATE and leaves the room when the line stops being Active", () => {
    const room = fakeRoomClient();
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );

    feed({ type: "CALL_STATE", state: "Active" });
    expect(result.current.callState).toBe("Active");
    expect(room.leaves).toBe(0);

    feed({ type: "CALL_STATE", state: "Idle" });
    expect(result.current.callState).toBe("Idle");
    expect(room.leaves).toBe(1);
  });

  it("does not leave the room while staying Active (party-line churn)", () => {
    const room = fakeRoomClient();
    renderHook(() => usePresence(10001, "m-1", {}, () => room));

    feed({ type: "CALL_STATE", state: "Active" });
    feed({
      type: "JOIN_ROOM",
      room: "home-10001",
      token: "tok-abc",
      url: LK_URL,
    });
    // A participant leaving/joining keeps the line Active -> still in the room.
    feed({
      type: "ON_THE_LINE",
      members: [{ id: "m-1", name: "Alice" }],
    });
    feed({ type: "CALL_STATE", state: "Active" });

    expect(room.leaves).toBe(0);
  });

  it("leaves the room and closes the socket on unmount", () => {
    const room = fakeRoomClient();
    const { unmount } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );

    feed({ type: "CALL_STATE", state: "Active" });
    unmount();

    expect(room.leaves).toBe(1);
    expect(captured.closed).toBe(true);
  });
});

describe("usePresence blocked call audio (PR-E2)", () => {
  it("surfaces a blocked-playback report as audioBlocked and resumes via enableAudio", () => {
    const room = fakeRoomClient();
    let callbacks: RoomClientCallbacks | undefined;
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, (cb) => {
        callbacks = cb;
        return room;
      }),
    );
    expect(result.current.audioBlocked).toBe(false);

    act(() => callbacks?.onAudioPlaybackBlocked(true));
    expect(result.current.audioBlocked).toBe(true);

    act(() => result.current.enableAudio());
    expect(room.startAudioCalls).toBe(1);

    act(() => callbacks?.onAudioPlaybackBlocked(false));
    expect(result.current.audioBlocked).toBe(false);
  });

  it("clears audioBlocked when the line leaves Active", () => {
    const room = fakeRoomClient();
    let callbacks: RoomClientCallbacks | undefined;
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, (cb) => {
        callbacks = cb;
        return room;
      }),
    );

    feed({ type: "CALL_STATE", state: "Active" });
    act(() => callbacks?.onAudioPlaybackBlocked(true));
    expect(result.current.audioBlocked).toBe(true);

    feed({ type: "CALL_STATE", state: "Idle" });
    expect(result.current.audioBlocked).toBe(false);
  });
});

describe("usePresence call audio errors (PR-E4)", () => {
  /** A room client whose join() outcome each test scripts in order. */
  function scriptedRoomClient(
    outcomes: Array<AudioErrorKind | null>,
  ): LiveKitRoomClient {
    const room = fakeRoomClient();
    return {
      ...room,
      join: async (name: string, token: string, url: string) => {
        await room.join(name, token, url);
        const outcome = outcomes.shift() ?? null;
        if (outcome !== null) {
          throw new AudioJoinError(outcome, new Error("boom"));
        }
      },
    };
  }

  it.each(["connect", "microphone"] as const)(
    "surfaces a %s failure as audioError",
    async (kind) => {
      const room = scriptedRoomClient([kind]);
      const { result } = renderHook(() =>
        usePresence(10001, "m-1", {}, () => room),
      );
      expect(result.current.audioError).toBeNull();

      feed({ type: "CALL_STATE", state: "Active" });
      feed({
        type: "JOIN_ROOM",
        room: "home-10001",
        token: "tok",
        url: LK_URL,
      });

      await waitFor(() => expect(result.current.audioError).toBe(kind));
    },
  );

  it("clears audioError when the line leaves Active", async () => {
    const room = scriptedRoomClient(["connect"]);
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );
    feed({ type: "CALL_STATE", state: "Active" });
    feed({
      type: "JOIN_ROOM",
      room: "home-10001",
      token: "tok",
      url: LK_URL,
    });
    await waitFor(() => expect(result.current.audioError).toBe("connect"));

    feed({ type: "CALL_STATE", state: "Idle" });

    expect(result.current.audioError).toBeNull();
  });

  it("clears audioError on a later successful join", async () => {
    const room = scriptedRoomClient(["microphone", null]);
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );
    feed({ type: "CALL_STATE", state: "Active" });
    feed({
      type: "JOIN_ROOM",
      room: "home-10001",
      token: "tok",
      url: LK_URL,
    });
    await waitFor(() => expect(result.current.audioError).toBe("microphone"));

    feed({
      type: "JOIN_ROOM",
      room: "home-10001",
      token: "tok",
      url: LK_URL,
    });

    await waitFor(() => expect(result.current.audioError).toBeNull());
  });

  it("ignores a join failure that settles after the line already left Active", async () => {
    let rejectJoin: ((err: unknown) => void) | undefined;
    const room: LiveKitRoomClient = {
      ...fakeRoomClient(),
      join: () =>
        new Promise<void>((_, reject) => {
          rejectJoin = reject;
        }),
    };
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );
    feed({ type: "CALL_STATE", state: "Active" });
    feed({
      type: "JOIN_ROOM",
      room: "home-10001",
      token: "tok",
      url: LK_URL,
    });
    feed({ type: "CALL_STATE", state: "Idle" });

    await act(async () => {
      rejectJoin?.(new AudioJoinError("connect", new Error("late")));
    });

    expect(result.current.audioError).toBeNull();
  });
});

describe("usePresence phonebook-changed signal (PR-D4)", () => {
  beforeEach(() => {
    captured.onServerMessage = undefined;
    captured.onWhosHome = undefined;
    captured.closed = false;
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  it("invokes onPhonebookChanged when a PHONEBOOK_CHANGED frame arrives", () => {
    const room = fakeRoomClient();
    const onPhonebookChanged = vi.fn();
    renderHook(() =>
      usePresence(10001, "m-1", { onPhonebookChanged }, () => room),
    );

    feed({ type: "PHONEBOOK_CHANGED" });
    expect(onPhonebookChanged).toHaveBeenCalledTimes(1);

    // A second change signals again — the caller re-fetches each time.
    feed({ type: "PHONEBOOK_CHANGED" });
    expect(onPhonebookChanged).toHaveBeenCalledTimes(2);
  });

  it("ignores PHONEBOOK_CHANGED when no handler is wired (no throw)", () => {
    const room = fakeRoomClient();
    renderHook(() => usePresence(10001, "m-1", {}, () => room));

    expect(() => feed({ type: "PHONEBOOK_CHANGED" })).not.toThrow();
  });
});

describe("usePresence message-waiting signal (PR-G5)", () => {
  beforeEach(() => {
    captured.onServerMessage = undefined;
    captured.onWhosHome = undefined;
    captured.closed = false;
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  it("invokes onMessageWaiting with the indicator from each MESSAGE_WAITING frame", () => {
    const room = fakeRoomClient();
    const onMessageWaiting = vi.fn();
    renderHook(() =>
      usePresence(10001, "m-1", { onMessageWaiting }, () => room),
    );

    feed({ type: "MESSAGE_WAITING", waiting: true });
    feed({ type: "MESSAGE_WAITING", waiting: false });
    expect(onMessageWaiting.mock.calls).toEqual([[true], [false]]);
  });

  it("invokes onHomeUpdated and onSessionRevoked from their frames (PR-H4)", () => {
    const room = fakeRoomClient();
    const onHomeUpdated = vi.fn();
    const onSessionRevoked = vi.fn();
    renderHook(() =>
      usePresence(
        10001,
        "m-1",
        { onHomeUpdated, onSessionRevoked },
        () => room,
      ),
    );

    feed({ type: "HOME_UPDATED", homeName: "The Smiths" });
    feed({ type: "SESSION_REVOKED", reason: "rekeyed" });
    expect(onHomeUpdated).toHaveBeenCalledWith("The Smiths");
    expect(onSessionRevoked).toHaveBeenCalledWith("rekeyed");
  });
});

describe("usePresence machine-answered signal (PR-F6)", () => {
  beforeEach(() => {
    captured.onServerMessage = undefined;
    captured.onWhosHome = undefined;
    captured.closed = false;
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  it("invokes onMachineAnswered with the offer and leaves the call state alone", () => {
    const room = fakeRoomClient();
    const onMachineAnswered = vi.fn();
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", { onMachineAnswered }, () => room),
    );
    feed({ type: "CALL_STATE", state: "Dialing" });

    const offer = {
      type: "MACHINE_ANSWERED" as const,
      token: "tok",
      toHome: 10002,
      maxSeconds: 120,
      hasGreeting: false,
    };
    feed(offer);
    expect(onMachineAnswered).toHaveBeenCalledTimes(1);
    expect(onMachineAnswered).toHaveBeenCalledWith(offer);
    // The caller's line stays Dialing while it leaves a message.
    expect(result.current.callState).toBe("Dialing");
  });

  it("ignores MACHINE_ANSWERED when no handler is wired (no throw)", () => {
    const room = fakeRoomClient();
    renderHook(() => usePresence(10001, "m-1", {}, () => room));
    expect(() =>
      feed({
        type: "MACHINE_ANSWERED",
        token: "tok",
        toHome: 10002,
        maxSeconds: 120,
        hasGreeting: true,
      }),
    ).not.toThrow();
  });
});

describe("usePresence who's-on-the-line roster", () => {
  beforeEach(() => {
    captured.onServerMessage = undefined;
    captured.onWhosHome = undefined;
    captured.closed = false;
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  it("starts with an empty on-the-line roster", () => {
    const room = fakeRoomClient();
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );

    expect(result.current.onTheLine).toEqual([]);
  });

  it("updates the on-the-line roster live as ON_THE_LINE arrives", () => {
    const room = fakeRoomClient();
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );

    feed({ type: "ON_THE_LINE", members: [{ id: "m-1", name: "Alice" }] });
    expect(result.current.onTheLine).toEqual([{ id: "m-1", name: "Alice" }]);

    // A housemate joins the party line — the roster grows live.
    feed({
      type: "ON_THE_LINE",
      members: [
        { id: "m-1", name: "Alice" },
        { id: "m-2", name: "Bob" },
      ],
    });
    expect(result.current.onTheLine).toEqual([
      { id: "m-1", name: "Alice" },
      { id: "m-2", name: "Bob" },
    ]);

    // Alice drops; the roster shrinks to just the remaining participant.
    feed({ type: "ON_THE_LINE", members: [{ id: "m-2", name: "Bob" }] });
    expect(result.current.onTheLine).toEqual([{ id: "m-2", name: "Bob" }]);

    // Everyone hangs up — the line goes quiet again.
    feed({ type: "ON_THE_LINE", members: [] });
    expect(result.current.onTheLine).toEqual([]);
  });

  it("keeps who's-on-the-line distinct from who's-home", () => {
    const room = fakeRoomClient();
    const { result } = renderHook(() =>
      usePresence(10001, "m-1", {}, () => room),
    );

    // Three members are home; only one is on the call. The two rosters are
    // tracked independently (Req 10.6 — on-the-line is distinct from who's-home).
    feedWhosHome([
      { id: "m-1", name: "Alice" },
      { id: "m-2", name: "Bob" },
      { id: "m-3", name: "Carol" },
    ]);
    feed({ type: "ON_THE_LINE", members: [{ id: "m-2", name: "Bob" }] });

    expect(result.current.whosHome).toEqual([
      { id: "m-1", name: "Alice" },
      { id: "m-2", name: "Bob" },
      { id: "m-3", name: "Carol" },
    ]);
    expect(result.current.onTheLine).toEqual([{ id: "m-2", name: "Bob" }]);

    // An ON_THE_LINE update does not disturb who's-home, and vice versa.
    feed({ type: "ON_THE_LINE", members: [] });
    expect(result.current.onTheLine).toEqual([]);
    expect(result.current.whosHome).toHaveLength(3);
  });
});
