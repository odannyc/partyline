/**
 * LiveKit room client for the Party Line handset.
 *
 * A call *is* a LiveKit room (design: one room per home line). When the backend
 * admits this browser — on pickup or a party-line join — it sends a JOIN_ROOM
 * frame carrying the room name, this participant's scoped access token, and the
 * LiveKit server URL to connect to (PR-F4: the URL comes from the backend's
 * config at runtime, so the build has no environment-specific address). This
 * module turns that frame into a live audio session: it connects to the LiveKit
 * server, publishes the local microphone, and plays the server-mixed audio of
 * the other participants (Requirements 9.4, 7.3/7.4 flow). Hanging up (or
 * leaving Active) disconnects, which unpublishes the mic and stops playback.
 *
 * The LiveKit SDK itself (Room, WebRTC, autoplay) is injected behind the
 * `RoomFactory` / `RoomLike` seam so the join/leave ORCHESTRATION — connect,
 * publish mic, attach/detach remote audio, single-session invariant — can be
 * unit-tested without a real browser, microphone, or socket. The browser wiring
 * (the real livekit-client Room) is supplied by `createBrowserRoom`.
 */

import {
  Room,
  RoomEvent,
  Track,
  type RemoteTrack,
  type RemoteTrackPublication,
  type RemoteParticipant,
} from "livekit-client";

/** The slice of a LiveKit Room this client drives. The real livekit-client
 * `Room` satisfies it; tests pass a fake. Keeping it narrow means a test never
 * has to stub the entire SDK surface. */
export interface RoomLike {
  /** Connect to the LiveKit server at `url` with the scoped access `token`. */
  connect(url: string, token: string): Promise<void>;
  /** Publish (or stop) the local microphone track. */
  setMicrophoneEnabled(enabled: boolean): Promise<void>;
  /** Leave the room: unpublishes local tracks and tears down subscriptions. */
  disconnect(): Promise<void>;
  /** Subscribe to a room event (used for remote audio track lifecycle). */
  on(event: string, listener: (...args: unknown[]) => void): void;
  /** Whether the browser currently allows this room to play audio. False when
   * the autoplay policy blocked playback until a user gesture (PR-E2). */
  readonly canPlaybackAudio: boolean;
  /** Resume blocked audio playback. Must be called from a user gesture. */
  startAudio(): Promise<void>;
}

/** Factory for a fresh RoomLike per join. Injected so tests swap in a fake and
 * the browser supplies a real livekit-client Room. */
export type RoomFactory = () => RoomLike;

/** The slice of a subscribed remote track the audio sink needs. A real
 * livekit-client RemoteTrack satisfies it; tests pass a plain fake. attach()
 * returns an element with the track's MediaStream bound (autoplaying for
 * audio), and detach() unbinds the track from every element it was attached to
 * and returns those elements. */
export interface AttachableTrack {
  sid?: string;
  kind?: string;
  attach(): HTMLMediaElement;
  detach(): HTMLMediaElement[];
}

/** How a subscribed remote audio track is played and later stopped. The browser
 * binds the track to a hidden, autoplaying <audio> element; tests record the
 * calls. detachAll() runs on leave so no element leaks when the room
 * disconnects without per-track unsubscribe events. */
export interface AudioSink {
  /** Start playing a newly subscribed remote audio track. */
  attach(track: AttachableTrack): void;
  /** Stop playing a previously attached track. */
  detach(track: AttachableTrack): void;
  /** Stop playing every still-attached track. */
  detachAll(): void;
}

/** Which step of joining call audio failed (PR-E4):
 * - "connect": the LiveKit room could not be joined; nothing is held.
 * - "microphone": the room joined (remote audio still plays) but publishing the
 *   local mic failed, so the other side cannot hear this participant. */
export type AudioErrorKind = "connect" | "microphone";

/** The rejection join() uses so callers can tell a connect failure from a mic
 * publish failure. `reason` carries the underlying SDK/browser error. */
export class AudioJoinError extends Error {
  readonly kind: AudioErrorKind;
  readonly reason: unknown;

  constructor(kind: AudioErrorKind, reason: unknown) {
    super(
      kind === "connect"
        ? "could not connect call audio"
        : "could not publish the microphone",
    );
    this.name = "AudioJoinError";
    this.kind = kind;
    this.reason = reason;
  }
}

/** The audio error kind a join rejection represents. An unexpected (non-typed)
 * rejection counts as a connect failure: the call audio did not come up. */
export function audioErrorKind(err: unknown): AudioErrorKind {
  return err instanceof AudioJoinError ? err.kind : "connect";
}

export interface LiveKitRoomClientOptions {
  /** Factory for the underlying Room. Defaults to the browser livekit-client. */
  createRoom?: RoomFactory;
  /** Where subscribed remote audio is played. Defaults to the browser sink. */
  audioSink?: AudioSink;
  /** Called with true when the browser blocks call audio playback (autoplay
   * policy) and with false once playback is allowed again (PR-E2). The UI uses
   * it to show a "Click to enable call audio" prompt that calls startAudio(). */
  onAudioPlaybackBlocked?: (blocked: boolean) => void;
}

/** A live (or idle) LiveKit session for one browser. Exactly one room is held
 * at a time: joining while already connected first leaves the previous room, so
 * a stray session can never linger (mirrors the one-line-per-home model). */
export interface LiveKitRoomClient {
  /** Join `room` with `token` on the LiveKit server at `url` (the
   * browser-facing URL the backend sends with JOIN_ROOM, PR-F4), connecting
   * and publishing the mic. Idempotent per room: a repeat join of the room this
   * client already holds is a no-op (it only retries the mic if the earlier
   * publish failed).
   *
   * Rejects with an AudioJoinError (PR-E4). kind "connect": the connect failed
   * and the client is idle again (nothing half-joined, no audio attached).
   * kind "microphone": the room IS joined and remote audio plays, but the mic
   * could not be published; currentRoom() still names the room. */
  join(room: string, token: string, url: string): Promise<void>;
  /** Leave the current room (if any): disconnect, unpublish the mic, stop
   * playback. Safe to call when already idle. */
  leave(): Promise<void>;
  /** The room currently joined, or null when idle. Exposed for tests/UI. */
  currentRoom(): string | null;
  /** Resume call audio the browser blocked under its autoplay policy. Call it
   * from a user gesture (a click). A no-op when no room is held. */
  startAudio(): Promise<void>;
}

/**
 * createLiveKitRoomClient builds the orchestrator over an injected Room factory.
 * It owns the single-session invariant and the connect → publish-mic →
 * play-remote-audio sequence, independent of the SDK so it is unit-testable.
 */
export function createLiveKitRoomClient(
  options: LiveKitRoomClientOptions,
): LiveKitRoomClient {
  const {
    createRoom = () => createBrowserRoom(),
    audioSink = browserAudioSink(),
    onAudioPlaybackBlocked,
  } = options;

  let active: RoomLike | null = null;
  let activeRoom: string | null = null;
  // Whether the held session's mic is published. False after a failed publish
  // so a repeat join of the same room retries it instead of no-opping.
  let micPublished = false;
  // The room most recently created by join(), set before connect so events that
  // fire during connect are handled, and cleared on teardown so late events from
  // a torn-down room never attach audio or report a stale autoplay state.
  let current: RoomLike | null = null;

  const reportPlayback = (lk: RoomLike): void => {
    if (current === lk) {
      onAudioPlaybackBlocked?.(!lk.canPlaybackAudio);
    }
  };
  // In-flight join/leave promise so overlapping calls serialize instead of
  // racing two connects (which would strand a room).
  let pending: Promise<void> = Promise.resolve();

  const run = <T>(work: () => Promise<T>): Promise<T> => {
    const next = pending.then(work, work);
    // Keep the chain alive even if `work` rejects, so later calls still queue.
    pending = next.then(
      () => undefined,
      () => undefined,
    );
    return next;
  };

  const teardown = async (): Promise<void> => {
    current = null;
    if (active === null) {
      return;
    }
    const room = active;
    active = null;
    activeRoom = null;
    micPublished = false;
    try {
      await room.disconnect();
    } finally {
      // Disconnect may not emit TrackUnsubscribed for every track (and events
      // from this room are ignored now), so drop every remaining element.
      audioSink.detachAll();
    }
  };

  // Publish the local mic on the held session. Rejects with a "microphone"
  // AudioJoinError on failure but leaves the session connected.
  const publishMic = async (lk: RoomLike): Promise<void> => {
    try {
      await lk.setMicrophoneEnabled(true);
    } catch (err) {
      throw new AudioJoinError("microphone", err);
    }
    if (active === lk) {
      micPublished = true;
    }
  };

  return {
    join(room: string, token: string, url: string): Promise<void> {
      return run(async () => {
        // Already on this exact room: nothing to do (a duplicate JOIN_ROOM, or
        // a party-line re-admit for the room we already hold).
        if (activeRoom === room && active !== null) {
          if (!micPublished) {
            await publishMic(active);
          }
          return;
        }
        // Switching rooms (or recovering a stale session): leave first so only
        // one session is ever live.
        await teardown();

        const lk = createRoom();
        current = lk;
        // Play each remote audio track as it is subscribed, and stop it when it
        // unsubscribes, so the caller hears every participant (server-mixed) and
        // no element leaks when someone drops. livekit-client does not play
        // remote audio by itself: the sink must bind the track via attach().
        lk.on(RoomEvent.TrackSubscribed, (...args: unknown[]) => {
          const track = args[0] as AttachableTrack | undefined;
          if (current === lk && track?.kind === Track.Kind.Audio) {
            audioSink.attach(track);
          }
        });
        lk.on(RoomEvent.TrackUnsubscribed, (...args: unknown[]) => {
          const track = args[0] as AttachableTrack | undefined;
          if (current === lk && track?.kind === Track.Kind.Audio) {
            audioSink.detach(track);
          }
        });
        // The browser's autoplay policy can block playback until a user
        // gesture; the SDK reports changes here and canPlaybackAudio holds the
        // current answer.
        lk.on(RoomEvent.AudioPlaybackStatusChanged, () => {
          reportPlayback(lk);
        });

        try {
          await lk.connect(url, token);
        } catch (err) {
          // Connect failed: leave nothing half-joined. Ignore further events
          // from this room, best-effort disconnect it, and drop any audio a
          // TrackSubscribed may have attached mid-connect.
          current = null;
          try {
            await lk.disconnect();
          } catch {
            // The room never came up; a failing disconnect changes nothing.
          }
          audioSink.detachAll();
          throw new AudioJoinError("connect", err);
        }
        active = lk;
        activeRoom = room;
        micPublished = false;
        // Report a playback block that was already in place at connect time
        // (no status-change event fires for the initial state).
        reportPlayback(lk);
        // Publish the mic so the other end can hear this participant. A failure
        // keeps the session: the participant can still hear the call.
        await publishMic(lk);
      });
    },
    leave(): Promise<void> {
      return run(teardown);
    },
    currentRoom(): string | null {
      return activeRoom;
    },
    async startAudio(): Promise<void> {
      const lk = current;
      if (lk === null) {
        return;
      }
      await lk.startAudio();
      reportPlayback(lk);
    },
  };
}

/**
 * createBrowserRoom adapts the real livekit-client `Room` to RoomLike. Used in
 * the app; tests inject a fake RoomFactory instead so no WebRTC is touched.
 */
export function createBrowserRoom(): RoomLike {
  const room = new Room({ adaptiveStream: true, dynacast: true });
  return {
    connect: (url, token) => room.connect(url, token),
    setMicrophoneEnabled: (enabled) =>
      room.localParticipant.setMicrophoneEnabled(enabled).then(() => undefined),
    disconnect: () => room.disconnect(),
    get canPlaybackAudio() {
      return room.canPlaybackAudio;
    },
    startAudio: () => room.startAudio(),
    on: (event, listener) => {
      room.on(
        event as RoomEvent,
        listener as (
          track: RemoteTrack,
          pub: RemoteTrackPublication,
          participant: RemoteParticipant,
        ) => void,
      );
    },
  };
}

/**
 * browserAudioSink plays subscribed remote audio. track.attach() returns an
 * element with the track's MediaStream bound; the sink makes it hidden and
 * autoplaying and appends it to the document. On detach it unbinds the track
 * (track.detach()) and removes every element it was attached to. detachAll()
 * does the same for every remembered track. No-op without a document.
 */
export function browserAudioSink(): AudioSink {
  const elements = new Map<AttachableTrack, HTMLMediaElement[]>();

  const detach = (track: AttachableTrack): void => {
    const remembered = elements.get(track) ?? [];
    elements.delete(track);
    const unbound = track.detach();
    for (const el of new Set([...remembered, ...unbound])) {
      el.remove();
    }
  };

  return {
    attach(track: AttachableTrack) {
      if (typeof document === "undefined" || elements.has(track)) {
        return;
      }
      const el = track.attach();
      el.autoplay = true;
      el.hidden = true;
      el.style.display = "none";
      if (track.sid) {
        el.dataset.livekitTrack = track.sid;
      }
      document.body.appendChild(el);
      elements.set(track, [el]);
    },
    detach,
    detachAll() {
      for (const track of [...elements.keys()]) {
        detach(track);
      }
    },
  };
}
