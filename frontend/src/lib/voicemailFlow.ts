/**
 * The caller-side "leave a message" flow (PR-F6 / D-PR-F6).
 *
 * When the callee's answering machine picks up, the backend sends this
 * browser MACHINE_ANSWERED with a single-use voicemail token. The flow then:
 *
 *   greeting  play the callee's greeting (fetched with the token), or a short
 *             spoken default prompt when there is none or it fails
 *   beep      play the MACHINE_BEEP cue
 *   recording capture the mic with MediaRecorder, counting down from
 *             maxSeconds
 *   uploading the caller hung up or the time ran out: upload the clip
 *   sent / failed   a brief notice, then back to idle
 *
 * micUnavailable replaces the whole sequence when the page can't use the mic
 * (or the recorder can't open it): nothing is recorded and the notice stays
 * until the caller hangs up.
 *
 * Hanging up before recording starts cancels the flow and uploads nothing.
 * Hanging up while recording stops the recorder and uploads exactly once.
 *
 * The flow is plain TypeScript with every browser seam injected (greeting
 * fetch, upload, clip playback, speech, beep, recorder, mic check, clock), so
 * it is tested without React or real media. useVoicemail wraps it for React.
 */
import { ApiError } from "./api";
import type { MicAvailability } from "./mediaSupport";
import type { SoundHandle } from "./transitionSounds";
import type { MachineAnsweredMsg } from "./wsMessages";

/** The UI phases of the flow. Every non-idle phase names the callee home so
 * the panel can say who the message is for. */
export type VoicemailState =
  | { phase: "idle" }
  | { phase: "greeting"; toHome: number }
  | { phase: "beep"; toHome: number }
  | { phase: "recording"; toHome: number; secondsLeft: number }
  | { phase: "uploading"; toHome: number }
  | { phase: "sent"; toHome: number }
  | { phase: "failed"; toHome: number }
  | { phase: "micUnavailable"; toHome: number };

export const VOICEMAIL_IDLE: VoicemailState = { phase: "idle" };

/** A playing clip or utterance. `done` settles when it finishes (rejects when
 * playback failed); `stop()` halts it and is always safe to call. */
export interface PlaybackHandle {
  done: Promise<void>;
  stop: () => void;
}

/** An open microphone recorder. `start()` begins capture; `stop()` ends it
 * and resolves the clip (typed with the recorder's actual MIME type);
 * `release()` stops the mic tracks and is idempotent. */
export interface VoicemailRecorder {
  readonly mimeType: string;
  start: () => void;
  stop: () => Promise<Blob>;
  release: () => void;
}

/** Timer and time seams, so tests control the countdown and the delays. */
export interface VoicemailClock {
  now: () => number;
  setTimeout: (fn: () => void, ms: number) => unknown;
  clearTimeout: (id: unknown) => void;
  setInterval: (fn: () => void, ms: number) => unknown;
  clearInterval: (id: unknown) => void;
}

/** Everything the flow touches outside itself. */
export interface VoicemailDeps {
  /** The greeting audio, or null when the home has none. */
  fetchGreeting: (token: string) => Promise<Blob | null>;
  /** Upload the clip; rejects (ideally with ApiError) on failure. */
  upload: (token: string, clip: Blob, durationSeconds: number) => Promise<void>;
  /** Play a fetched greeting clip. */
  playClip: (clip: Blob) => PlaybackHandle;
  /** Speak the default prompt, or null when speech isn't available. */
  speak: (text: string) => PlaybackHandle | null;
  /** Play the answering-machine beep cue. */
  playBeep: () => SoundHandle;
  /** Open the mic and build a recorder (not yet started). */
  createRecorder: () => Promise<VoicemailRecorder>;
  /** Whether the page can use the microphone at all. */
  micStatus: () => MicAvailability;
  clock: VoicemailClock;
}

/** The flow's controls. */
export interface VoicemailFlow {
  /** Begin (or replace) a flow for a MACHINE_ANSWERED offer. */
  start: (offer: MachineAnsweredMsg) => void;
  /** The caller hung up the handset. */
  hangUp: () => void;
  /** Tear everything down without uploading (unmount / identity change). */
  dispose: () => void;
}

/** The default prompt, spoken when the home has no usable greeting. */
export const DEFAULT_VOICEMAIL_PROMPT =
  "Nobody can come to the phone. Please leave a message after the beep.";
/** How long to wait for the beep cue (0.35 s) before opening the mic, so the
 * beep is not on the recording. */
export const BEEP_MS = 450;
/** Longest a greeting may play before the flow moves on to the beep. Greetings
 * are short; this only guarantees progress if `ended` never fires. */
export const GREETING_MAX_MS = 60_000;
/** Longest the spoken prompt may take (speech `onend` sometimes never fires). */
export const PROMPT_MAX_MS = 10_000;
/** How long the sent / failed notice stays up. */
export const NOTICE_MS = 3_000;
/** How often the countdown re-reads the clock. */
const TICK_MS = 250;

/** The default clock: the global timers, resolved at call time so fake timers
 * installed later still apply. */
export const browserClock: VoicemailClock = {
  now: () => Date.now(),
  setTimeout: (fn, ms) => globalThis.setTimeout(fn, ms),
  clearTimeout: (id) =>
    globalThis.clearTimeout(id as ReturnType<typeof setTimeout>),
  setInterval: (fn, ms) => globalThis.setInterval(fn, ms),
  clearInterval: (id) =>
    globalThis.clearInterval(id as ReturnType<typeof setInterval>),
};

/** A failed save (5xx) or a network error leaves the token usable, so one
 * retry is worthwhile. A 4xx means the clip or token was refused for good. */
function retryable(err: unknown): boolean {
  return !(err instanceof ApiError) || err.status >= 500;
}

/**
 * createVoicemailFlow builds the flow controller. onChange receives every
 * state change. Each offer runs under a generation number: anything async that
 * settles after the flow was cancelled, replaced, or disposed sees a stale
 * generation and does nothing (a late recorder is released immediately).
 */
export function createVoicemailFlow(
  deps: VoicemailDeps,
  onChange: (state: VoicemailState) => void,
): VoicemailFlow {
  const { clock } = deps;
  let gen = 0;
  let disposed = false;
  let state: VoicemailState = VOICEMAIL_IDLE;
  let offer: MachineAnsweredMsg | null = null;
  let playback: PlaybackHandle | null = null;
  let beep: SoundHandle | null = null;
  let recorder: VoicemailRecorder | null = null;
  let recordStartedAt = 0;
  const timeouts = new Set<unknown>();
  let tick: unknown = null;

  const set = (next: VoicemailState) => {
    state = next;
    if (!disposed) {
      onChange(next);
    }
  };

  // Schedule fn for this generation only.
  const after = (ms: number, g: number, fn: () => void): unknown => {
    const id = clock.setTimeout(() => {
      timeouts.delete(id);
      if (g === gen) {
        fn();
      }
    }, ms);
    timeouts.add(id);
    return id;
  };

  const cancelTimer = (id: unknown) => {
    if (timeouts.delete(id)) {
      clock.clearTimeout(id);
    }
  };

  const clearTimers = () => {
    for (const id of timeouts) {
      clock.clearTimeout(id);
    }
    timeouts.clear();
    if (tick !== null) {
      clock.clearInterval(tick);
      tick = null;
    }
  };

  const stopAudio = () => {
    playback?.stop();
    playback = null;
    beep?.stop();
    beep = null;
  };

  const releaseMic = () => {
    recorder?.release();
    recorder = null;
  };

  // End the current offer: no upload, no lingering audio, timers, or mic.
  const teardown = () => {
    gen += 1;
    stopAudio();
    clearTimers();
    releaseMic();
    offer = null;
  };

  // Play a clip or utterance to completion (or the cap). Resolves true when it
  // finished or hit the cap, false when playback failed.
  const playUntilDone = (
    handle: PlaybackHandle,
    g: number,
    capMs: number,
  ): Promise<boolean> => {
    playback = handle;
    return new Promise<boolean>((resolve) => {
      let settled = false;
      let cap: unknown = null;
      const finish = (ok: boolean) => {
        if (settled) {
          return;
        }
        settled = true;
        cancelTimer(cap);
        if (playback === handle) {
          handle.stop();
          playback = null;
        }
        resolve(ok);
      };
      cap = after(capMs, g, () => finish(true));
      handle.done.then(
        () => finish(true),
        () => finish(false),
      );
    });
  };

  const showNotice = (g: number, phase: "sent" | "failed", toHome: number) => {
    if (g !== gen) {
      return;
    }
    set({ phase, toHome });
    after(NOTICE_MS, g, () => {
      offer = null;
      set(VOICEMAIL_IDLE);
    });
  };

  const upload = async (
    token: string,
    clip: Blob,
    durationSeconds: number,
  ): Promise<boolean> => {
    try {
      await deps.upload(token, clip, durationSeconds);
      return true;
    } catch (err) {
      if (!retryable(err)) {
        return false;
      }
    }
    try {
      await deps.upload(token, clip, durationSeconds);
      return true;
    } catch {
      return false;
    }
  };

  // Stop recording and upload. Runs once per offer: the phase leaves
  // "recording" synchronously, so a second call (hangup racing the max-length
  // timer) is a no-op. The mic is released right away; the upload itself is
  // not cancelled by a later teardown, since the caller already left the
  // message. Only the notice is tied to the generation.
  const finishRecording = async (g: number) => {
    const rec = recorder;
    const current = offer;
    if (g !== gen || state.phase !== "recording" || !rec || !current) {
      return;
    }
    const elapsed = (clock.now() - recordStartedAt) / 1000;
    const durationSeconds = Math.min(current.maxSeconds, Math.max(0, elapsed));
    clearTimers();
    set({ phase: "uploading", toHome: current.toHome });

    const clipPromise = rec.stop();
    rec.release();
    if (recorder === rec) {
      recorder = null;
    }
    let clip: Blob | null = null;
    try {
      clip = await clipPromise;
    } catch {
      clip = null;
    }
    if (!clip || clip.size === 0) {
      showNotice(g, "failed", current.toHome);
      return;
    }
    const ok = await upload(current.token, clip, durationSeconds);
    showNotice(g, ok ? "sent" : "failed", current.toHome);
  };

  const openAndRecord = async (g: number, current: MachineAnsweredMsg) => {
    let rec: VoicemailRecorder;
    try {
      rec = await deps.createRecorder();
    } catch {
      if (g === gen) {
        set({ phase: "micUnavailable", toHome: current.toHome });
      }
      return;
    }
    if (g !== gen) {
      // Cancelled while the mic was opening: never leave it open.
      rec.release();
      return;
    }
    recorder = rec;
    try {
      rec.start();
    } catch {
      releaseMic();
      set({ phase: "micUnavailable", toHome: current.toHome });
      return;
    }
    recordStartedAt = clock.now();
    const { maxSeconds, toHome } = current;
    set({ phase: "recording", toHome, secondsLeft: maxSeconds });
    tick = clock.setInterval(() => {
      if (g !== gen || state.phase !== "recording") {
        return;
      }
      const elapsed = (clock.now() - recordStartedAt) / 1000;
      const left = Math.max(0, Math.ceil(maxSeconds - elapsed));
      if (left !== state.secondsLeft) {
        set({ phase: "recording", toHome, secondsLeft: left });
      }
    }, TICK_MS);
    after(maxSeconds * 1000, g, () => void finishRecording(g));
  };

  const beepThenRecord = (g: number, current: MachineAnsweredMsg) => {
    set({ phase: "beep", toHome: current.toHome });
    try {
      beep = deps.playBeep();
    } catch {
      beep = null;
    }
    after(BEEP_MS, g, () => {
      beep = null;
      void openAndRecord(g, current);
    });
  };

  const runPrompt = async (g: number, current: MachineAnsweredMsg) => {
    let played = false;
    if (current.hasGreeting) {
      try {
        const clip = await deps.fetchGreeting(current.token);
        if (g !== gen) {
          return;
        }
        if (clip) {
          played = await playUntilDone(deps.playClip(clip), g, GREETING_MAX_MS);
        }
      } catch {
        played = false;
      }
      if (g !== gen) {
        return;
      }
    }
    if (!played) {
      let spoken: PlaybackHandle | null = null;
      try {
        spoken = deps.speak(DEFAULT_VOICEMAIL_PROMPT);
      } catch {
        spoken = null;
      }
      if (spoken) {
        await playUntilDone(spoken, g, PROMPT_MAX_MS);
        if (g !== gen) {
          return;
        }
      }
    }
    beepThenRecord(g, current);
  };

  return {
    start: (next) => {
      if (disposed) {
        return;
      }
      teardown();
      const g = gen;
      offer = next;
      if (deps.micStatus() !== "ok") {
        set({ phase: "micUnavailable", toHome: next.toHome });
        return;
      }
      set({ phase: "greeting", toHome: next.toHome });
      void runPrompt(g, next);
    },
    hangUp: () => {
      switch (state.phase) {
        case "greeting":
        case "beep":
        case "micUnavailable":
          // Nothing recorded yet: stop playback, upload nothing, close.
          teardown();
          set(VOICEMAIL_IDLE);
          break;
        case "recording":
          void finishRecording(gen);
          break;
        default:
          // idle, or an upload / notice already under way.
          break;
      }
    },
    dispose: () => {
      teardown();
      disposed = true;
    },
  };
}
