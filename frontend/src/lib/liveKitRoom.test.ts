import { describe, expect, it } from "vitest";
import { RoomEvent, Track } from "livekit-client";
import {
  AudioJoinError,
  audioErrorKind,
  browserAudioSink,
  createLiveKitRoomClient,
  type AttachableTrack,
  type AudioSink,
  type RoomLike,
} from "./liveKitRoom";

/** A fake RoomLike recording the join/leave orchestration a test asserts: the
 * connect url+token, mic publish/unpublish, disconnect, and the event listeners
 * the client registers (so a test can fire TrackSubscribed/Unsubscribed). */
class FakeRoom implements RoomLike {
  connects: Array<{ url: string; token: string }> = [];
  micStates: boolean[] = [];
  disconnects = 0;
  startAudioCalls = 0;
  canPlaybackAudio = true;
  listeners = new Map<string, (...args: unknown[]) => void>();

  async startAudio(): Promise<void> {
    this.startAudioCalls += 1;
    this.canPlaybackAudio = true;
  }
  /** When set, connect() rejects with it (PR-E4 connect failure). */
  connectError: Error | null = null;
  /** When set, setMicrophoneEnabled(true) rejects with it (mic failure). */
  micError: Error | null = null;
  /** Fired during connect() before it settles, to simulate an event that
   * arrives while the connect is still in flight. */
  duringConnect: (() => void) | null = null;

  async connect(url: string, token: string): Promise<void> {
    this.connects.push({ url, token });
    this.duringConnect?.();
    if (this.connectError) {
      throw this.connectError;
    }
  }
  async setMicrophoneEnabled(enabled: boolean): Promise<void> {
    this.micStates.push(enabled);
    if (enabled && this.micError) {
      throw this.micError;
    }
  }
  async disconnect(): Promise<void> {
    this.disconnects += 1;
  }
  on(event: string, listener: (...args: unknown[]) => void): void {
    this.listeners.set(event, listener);
  }
  /** Fire a registered listener as the SDK would. */
  emit(event: string, ...args: unknown[]): void {
    this.listeners.get(event)?.(...args);
  }
}

/** A recording AudioSink so a test asserts remote audio playback attaches and
 * detaches with the subscribed track, and that leave detaches everything. */
function recordingSink(): AudioSink & {
  attached: AttachableTrack[];
  detached: AttachableTrack[];
  detachAllCalls: number;
} {
  const attached: AttachableTrack[] = [];
  const detached: AttachableTrack[] = [];
  const sink = {
    attached,
    detached,
    detachAllCalls: 0,
    attach: (track: AttachableTrack) => void attached.push(track),
    detach: (track: AttachableTrack) => void detached.push(track),
    detachAll: () => {
      sink.detachAllCalls += 1;
    },
  };
  return sink;
}

/** A fake remote track whose attach() returns a fresh <audio> element and whose
 * detach() returns every element it was attached to, like the SDK's track. */
function fakeTrack(
  kind: string,
  sid: string,
): AttachableTrack & { elements: HTMLMediaElement[]; detachCalls: number } {
  const track = {
    kind,
    sid,
    elements: [] as HTMLMediaElement[],
    detachCalls: 0,
    attach(): HTMLMediaElement {
      const el = document.createElement("audio");
      track.elements.push(el);
      return el;
    },
    detach(): HTMLMediaElement[] {
      track.detachCalls += 1;
      const els = track.elements;
      track.elements = [];
      return els;
    },
  };
  return track;
}

// The LiveKit URLs a JOIN_ROOM carries; the client connects to whichever the
// join names (PR-F4), with no URL of its own.
const SERVER = "ws://livekit.test:7880";
const OTHER_SERVER = "wss://partyline.livekit.cloud";

describe("createLiveKitRoomClient", () => {
  it("connects to the url from the join with the scoped token and publishes the mic", async () => {
    const room = new FakeRoom();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
    });

    await client.join("home-10001", "tok-abc", SERVER);

    expect(room.connects).toEqual([{ url: SERVER, token: "tok-abc" }]);
    expect(room.micStates).toEqual([true]);
    expect(client.currentRoom()).toBe("home-10001");
  });

  it("leaves the room: disconnects and clears the current room", async () => {
    const room = new FakeRoom();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
    });

    await client.join("home-10001", "tok-abc", SERVER);
    await client.leave();

    expect(room.disconnects).toBe(1);
    expect(client.currentRoom()).toBeNull();
  });

  it("re-joining the SAME room is a no-op (party-line re-admit)", async () => {
    const room = new FakeRoom();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
    });

    await client.join("home-10001", "tok-abc", SERVER);
    await client.join("home-10001", "tok-abc", SERVER);

    // Only one connect / one mic publish: the duplicate join did nothing.
    expect(room.connects).toHaveLength(1);
    expect(room.micStates).toEqual([true]);
    expect(room.disconnects).toBe(0);
  });

  it("switching rooms leaves the previous session before joining the next", async () => {
    const rooms: FakeRoom[] = [];
    const client = createLiveKitRoomClient({
      createRoom: () => {
        const r = new FakeRoom();
        rooms.push(r);
        return r;
      },
    });

    await client.join("home-10001", "tok-a", SERVER);
    await client.join("home-10002", "tok-b", OTHER_SERVER);

    expect(rooms).toHaveLength(2);
    // First session was torn down exactly once...
    expect(rooms[0].disconnects).toBe(1);
    // ...and the second session connected to the new room with its own token,
    // on the url that join named.
    expect(rooms[0].connects).toEqual([{ url: SERVER, token: "tok-a" }]);
    expect(rooms[1].connects).toEqual([{ url: OTHER_SERVER, token: "tok-b" }]);
    expect(client.currentRoom()).toBe("home-10002");
  });

  it("leave() is safe when already idle", async () => {
    const room = new FakeRoom();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
    });

    await client.leave();

    expect(room.disconnects).toBe(0);
    expect(client.currentRoom()).toBeNull();
  });

  it("plays each subscribed remote audio track and stops it on unsubscribe", async () => {
    const room = new FakeRoom();
    const sink = recordingSink();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
      audioSink: sink,
    });

    await client.join("home-10001", "tok-abc", SERVER);

    const audioTrack = fakeTrack(Track.Kind.Audio, "TR_audio");
    const videoTrack = fakeTrack(Track.Kind.Video, "TR_video");

    room.emit(RoomEvent.TrackSubscribed, audioTrack);
    room.emit(RoomEvent.TrackSubscribed, videoTrack); // ignored: not audio
    expect(sink.attached).toEqual([audioTrack]);

    room.emit(RoomEvent.TrackUnsubscribed, audioTrack);
    expect(sink.detached).toEqual([audioTrack]);
  });

  it("detaches every attached track on leave", async () => {
    const room = new FakeRoom();
    const sink = recordingSink();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
      audioSink: sink,
    });

    await client.join("home-10001", "tok-abc", SERVER);
    room.emit(RoomEvent.TrackSubscribed, fakeTrack(Track.Kind.Audio, "TR_a"));
    await client.leave();

    expect(sink.detachAllCalls).toBe(1);
    // A late event from the torn-down room is ignored.
    room.emit(RoomEvent.TrackSubscribed, fakeTrack(Track.Kind.Audio, "TR_b"));
    expect(sink.attached).toHaveLength(1);
  });

  it("reports blocked audio playback and resumes it via startAudio", async () => {
    const room = new FakeRoom();
    const reports: boolean[] = [];
    const client = createLiveKitRoomClient({
      createRoom: () => room,
      audioSink: recordingSink(),
      onAudioPlaybackBlocked: (blocked) => void reports.push(blocked),
    });

    await client.join("home-10001", "tok-abc", SERVER);
    // Playback allowed at connect time.
    expect(reports).toEqual([false]);

    room.canPlaybackAudio = false;
    room.emit(RoomEvent.AudioPlaybackStatusChanged, false);
    expect(reports).toEqual([false, true]);

    await client.startAudio();
    expect(room.startAudioCalls).toBe(1);
    expect(reports).toEqual([false, true, false]);
  });

  it("reports a playback block already in place at connect", async () => {
    const room = new FakeRoom();
    room.canPlaybackAudio = false;
    const reports: boolean[] = [];
    const client = createLiveKitRoomClient({
      createRoom: () => room,
      audioSink: recordingSink(),
      onAudioPlaybackBlocked: (blocked) => void reports.push(blocked),
    });

    await client.join("home-10001", "tok-abc", SERVER);

    expect(reports).toEqual([true]);
  });

  it("startAudio is a no-op when idle", async () => {
    const room = new FakeRoom();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
    });

    await client.startAudio();

    expect(room.startAudioCalls).toBe(0);
  });
});

describe("createLiveKitRoomClient audio errors (PR-E4)", () => {
  it("a connect failure rejects with kind connect and leaves the client idle", async () => {
    const room = new FakeRoom();
    room.connectError = new Error("ws refused");
    const sink = recordingSink();
    room.duringConnect = () =>
      room.emit(RoomEvent.TrackSubscribed, fakeTrack(Track.Kind.Audio, "TR"));
    const client = createLiveKitRoomClient({
      createRoom: () => room,
      audioSink: sink,
    });

    const err = await client.join("home-10001", "tok", SERVER).catch((e) => e);

    expect(err).toBeInstanceOf(AudioJoinError);
    expect(audioErrorKind(err)).toBe("connect");
    expect(client.currentRoom()).toBeNull();
    // Nothing half-joined: the room was disconnected, audio attached
    // mid-connect was dropped, and the mic was never touched.
    expect(room.disconnects).toBe(1);
    expect(sink.detachAllCalls).toBe(1);
    expect(room.micStates).toEqual([]);
    // Late events from the failed room are ignored.
    room.emit(RoomEvent.TrackSubscribed, fakeTrack(Track.Kind.Audio, "TR2"));
    expect(sink.attached).toHaveLength(1);
  });

  it("a mic failure rejects with kind microphone but stays connected to listen", async () => {
    const room = new FakeRoom();
    room.micError = new Error("NotAllowedError");
    const sink = recordingSink();
    const client = createLiveKitRoomClient({
      createRoom: () => room,
      audioSink: sink,
    });

    const err = await client.join("home-10001", "tok", SERVER).catch((e) => e);

    expect(audioErrorKind(err)).toBe("microphone");
    expect(client.currentRoom()).toBe("home-10001");
    expect(room.disconnects).toBe(0);
    // Remote audio still plays.
    const track = fakeTrack(Track.Kind.Audio, "TR");
    room.emit(RoomEvent.TrackSubscribed, track);
    expect(sink.attached).toEqual([track]);
  });

  it("a repeat join of the same room retries a failed mic publish", async () => {
    const room = new FakeRoom();
    room.micError = new Error("NotAllowedError");
    const client = createLiveKitRoomClient({
      createRoom: () => room,
    });
    await client.join("home-10001", "tok", SERVER).catch(() => undefined);

    room.micError = null;
    await client.join("home-10001", "tok", SERVER);

    expect(room.connects).toHaveLength(1);
    expect(room.micStates).toEqual([true, true]);
  });

  it("a join after a connect failure still runs (the chain stays alive)", async () => {
    const rooms: FakeRoom[] = [];
    const client = createLiveKitRoomClient({
      createRoom: () => {
        const r = new FakeRoom();
        r.connectError = rooms.length === 0 ? new Error("down") : null;
        rooms.push(r);
        return r;
      },
    });

    await client.join("home-10001", "tok", SERVER).catch(() => undefined);
    await client.join("home-10001", "tok", SERVER);

    expect(client.currentRoom()).toBe("home-10001");
    expect(rooms[1].micStates).toEqual([true]);
  });

  it("treats an untyped rejection as a connect failure", () => {
    expect(audioErrorKind(new Error("boom"))).toBe("connect");
  });
});

describe("browserAudioSink", () => {
  it("appends the track's attached element hidden and autoplaying, and removes it on detach", () => {
    const sink = browserAudioSink();
    const track = fakeTrack(Track.Kind.Audio, "TR_audio");

    sink.attach(track);

    const el = track.elements[0];
    expect(el).toBeDefined();
    expect(el.parentElement).toBe(document.body);
    expect(el.autoplay).toBe(true);
    expect(el.hidden).toBe(true);
    expect(el.dataset.livekitTrack).toBe("TR_audio");

    sink.detach(track);

    expect(track.detachCalls).toBe(1);
    expect(el.isConnected).toBe(false);
  });

  it("detachAll removes every remaining element", () => {
    const sink = browserAudioSink();
    const a = fakeTrack(Track.Kind.Audio, "TR_a");
    const b = fakeTrack(Track.Kind.Audio, "TR_b");
    sink.attach(a);
    sink.attach(b);
    const els = [a.elements[0], b.elements[0]];

    sink.detachAll();

    expect(a.detachCalls).toBe(1);
    expect(b.detachCalls).toBe(1);
    expect(els.every((el) => !el.isConnected)).toBe(true);
  });
});

// Guards against an accidental double-connect if join() is called twice before
// the first resolves (overlapping JOIN_ROOM frames): they serialize.
describe("createLiveKitRoomClient concurrency", () => {
  it("serializes overlapping joins of different rooms", async () => {
    const rooms: FakeRoom[] = [];
    const client = createLiveKitRoomClient({
      createRoom: () => {
        const r = new FakeRoom();
        rooms.push(r);
        return r;
      },
    });

    await Promise.all([
      client.join("home-10001", "tok-a", SERVER),
      client.join("home-10002", "tok-b", SERVER),
    ]);

    // Both joins ran; the final room is the last requested and only one session
    // is live (the first was torn down).
    expect(client.currentRoom()).toBe("home-10002");
    expect(rooms[0].disconnects).toBe(1);
  });
});
