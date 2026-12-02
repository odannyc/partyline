/**
 * Test fakes for the voicemail flow (PR-F6), shared by the flow and
 * HomeScreen tests: a manual clock, controllable playback handles, a fake
 * recorder, and a VoicemailDeps factory. Test-only; never imported by the app.
 */
import { vi } from "vitest";
import type {
  PlaybackHandle,
  VoicemailClock,
  VoicemailDeps,
  VoicemailRecorder,
} from "./voicemailFlow";
import type { MachineAnsweredMsg } from "./wsMessages";

/** A clock that only moves when advance() is called. Timers fire in due
 * order, and pending promise work is flushed after each one. */
export interface ManualClock extends VoicemailClock {
  advance: (ms: number) => Promise<void>;
  flush: () => Promise<void>;
  pending: () => number;
}

interface ManualTimer {
  at: number;
  fn: () => void;
  every: number | null;
}

export function createManualClock(): ManualClock {
  let now = 0;
  let nextId = 1;
  const timers = new Map<number, ManualTimer>();
  // A real macrotask turn drains every queued microtask.
  const flush = () => new Promise<void>((resolve) => setTimeout(resolve, 0));
  const add = (fn: () => void, ms: number, every: number | null) => {
    const id = nextId++;
    timers.set(id, { at: now + Math.max(0, ms), fn, every });
    return id;
  };
  const remove = (id: unknown) => {
    timers.delete(id as number);
  };
  return {
    now: () => now,
    setTimeout: (fn, ms) => add(fn, ms, null),
    clearTimeout: remove,
    setInterval: (fn, ms) => add(fn, ms, Math.max(1, ms)),
    clearInterval: remove,
    flush,
    pending: () => timers.size,
    advance: async (ms) => {
      const target = now + ms;
      await flush();
      for (;;) {
        let dueId: number | null = null;
        let due: ManualTimer | null = null;
        for (const [id, t] of timers) {
          if (t.at <= target && (due === null || t.at < due.at)) {
            due = t;
            dueId = id;
          }
        }
        if (due === null || dueId === null) {
          break;
        }
        now = due.at;
        if (due.every === null) {
          timers.delete(dueId);
        } else {
          due.at += due.every;
        }
        due.fn();
        await flush();
      }
      now = target;
    },
  };
}

/** A playback handle the test finishes or fails by hand. */
export interface FakePlayback extends PlaybackHandle {
  finish: () => void;
  fail: () => void;
  stop: ReturnType<typeof vi.fn>;
}

export function fakePlayback(): FakePlayback {
  let resolve: () => void = () => undefined;
  let reject: (err: Error) => void = () => undefined;
  const done = new Promise<void>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  // Never let a failed fake surface as an unhandled rejection.
  done.catch(() => undefined);
  return {
    done,
    finish: () => resolve(),
    fail: () => reject(new Error("playback failed")),
    stop: vi.fn(() => resolve()),
  };
}

/** A fake recorder whose start/stop/release are spies. stop() resolves a
 * non-empty clip typed with the recorder's mimeType. */
export interface FakeRecorder extends VoicemailRecorder {
  start: ReturnType<typeof vi.fn>;
  stop: ReturnType<typeof vi.fn>;
  release: ReturnType<typeof vi.fn>;
}

export function fakeRecorder(
  mimeType = "audio/webm;codecs=opus",
  log: string[] = [],
): FakeRecorder {
  return {
    mimeType,
    start: vi.fn(() => {
      log.push("record");
    }),
    stop: vi.fn(async () => new Blob(["voice"], { type: mimeType })),
    release: vi.fn(() => {
      log.push("release");
    }),
  };
}

/** Everything a test needs to drive one flow. */
export interface VoicemailFakes {
  deps: VoicemailDeps;
  clock: ManualClock;
  log: string[];
  greeting: FakePlayback;
  prompt: FakePlayback;
  recorder: FakeRecorder;
  beep: { stop: ReturnType<typeof vi.fn> };
}

/** Builds fake deps. Each seam logs what it did, in order, to `log`. */
export function voicemailFakes(
  over: Partial<VoicemailDeps> = {},
): VoicemailFakes {
  const log: string[] = [];
  const clock = createManualClock();
  const greeting = fakePlayback();
  const prompt = fakePlayback();
  const recorder = fakeRecorder("audio/webm;codecs=opus", log);
  const beep = { stop: vi.fn() };
  const deps: VoicemailDeps = {
    fetchGreeting: vi.fn(
      async () => new Blob(["greet"], { type: "audio/webm" }),
    ),
    upload: vi.fn(async () => {
      log.push("upload");
    }),
    playClip: vi.fn(() => {
      log.push("greeting");
      return greeting;
    }),
    speak: vi.fn(() => {
      log.push("prompt");
      return prompt;
    }),
    playBeep: vi.fn(() => {
      log.push("beep");
      return beep;
    }),
    createRecorder: vi.fn(async () => recorder),
    micStatus: () => "ok",
    clock,
    ...over,
  };
  return { deps, clock, log, greeting, prompt, recorder, beep };
}

/** A MACHINE_ANSWERED offer with overridable fields. */
export function machineAnswered(
  over: Partial<MachineAnsweredMsg> = {},
): MachineAnsweredMsg {
  return {
    type: "MACHINE_ANSWERED",
    token: "tok-123",
    toHome: 10002,
    maxSeconds: 120,
    hasGreeting: true,
    ...over,
  };
}
