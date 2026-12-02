/**
 * Party Line sound design — synthesized entirely at runtime with the Web Audio
 * API (Requirements 7.2, 7.3, 7.4). No binary audio assets ship with the app:
 * the classic telephone tones (dial tone, busy, ringback-style bell, off-hook,
 * connect blip, answering-machine beep) are sine/triangle oscillator tones, and
 * the mechanical bell, handset-lift / receiver-down clunks, and tape-clicks are
 * short filtered-noise / transient bursts. Everything carries a light "eerie"
 * tint — a touch of detune and a soft decay tail — so it reads as spooky
 * (Halloween "Resurrection" theme) without breaking the retro-telephone feel.
 *
 * The architecture keeps a clean, testable seam:
 *   - `soundSpecFor(event)` is a PURE function: event -> a declarative SoundSpec
 *     (a list of oscillator/noise voices with envelopes). This is table-tested
 *     directly, with no audio backend.
 *   - `createTransitionSoundPlayer(play)` injects the low-level player so tests
 *     assert the right cue fired without synthesizing real sound.
 *   - `browserSoundPlayer()` realizes a SoundSpec through an AudioContext. It is
 *     a guarded no-op when Web Audio is unavailable (jsdom under test) or when
 *     autoplay is blocked, so a missing/blocked sound never breaks the call
 *     flow.
 *
 * The public API shape from the previous file-based scaffold is preserved:
 * `HandsetTransition`, `transitionSoundFor`, and `createTransitionSoundPlayer`
 * still exist (HomeScreen keeps working), extended to the full event set.
 */

/**
 * Every sound cue in the design. The handset transitions (PICKUP, HANGUP, BUSY)
 * are preserved from the original scaffold; the set is extended to cover the
 * full telephony + answering-machine sound design:
 *
 *  - RING          inbound mechanical bell (alongside the visual bell)
 *  - DIAL_TONE     steady tone when off-hook with nothing dialed yet
 *  - OFF_HOOK      the receiver-lift clunk when going off-hook to dial
 *  - PICKUP        handset-lift when a call is answered/joined
 *  - CONNECT       a short blip when the room connects (call goes Active)
 *  - BUSY          busy tone on a competing dial that hits an owned line
 *  - HANGUP        receiver-down clunk when leaving the call
 *  - MACHINE_BEEP  the answering-machine "leave a message after the beep" beep
 *  - TAPE_CLICK    the mechanical tape click on play/delete in the inbox
 */
export type SoundEvent =
  | "RING"
  | "DIAL_TONE"
  | "OFF_HOOK"
  | "PICKUP"
  | "CONNECT"
  | "BUSY"
  | "HANGUP"
  | "MACHINE_BEEP"
  | "TAPE_CLICK";

/**
 * The handset transitions the original scaffold exposed, kept as a named subset
 * of SoundEvent so HomeScreen's `playTransition(transition)` seam is unchanged.
 * PICKUP fires on answer/join (handset lifted), HANGUP on leave (receiver down),
 * BUSY when a competing dial hits a line a different call already owns (Req
 * 11.3).
 */
export type HandsetTransition = "PICKUP" | "HANGUP" | "BUSY";

/** A single synthesized voice in a sound. `tone` is a pitched oscillator;
 * `noise` is a filtered white-noise burst (for clunks/clicks/bell transients).
 * Each voice has its own gain envelope so a SoundSpec fully describes the cue
 * without any imperative audio code — keeping the mapping pure and testable. */
export type SoundVoice =
  | {
      kind: "tone";
      /** Oscillator shape (a subset of the Web Audio OscillatorType literals;
       * spelled out so lint's no-undef doesn't trip on the DOM lib type). */
      wave: "sine" | "triangle" | "square" | "sawtooth";
      /** Base frequency in Hz. */
      freq: number;
      /** Eerie detune in cents applied on top of `freq` (0 = none). */
      detune: number;
      /** Seconds to wait after the sound starts before this voice sounds. */
      start: number;
      /** Voice duration in seconds. */
      duration: number;
      /** Peak gain (0..1). */
      gain: number;
    }
  | {
      kind: "noise";
      /** Lowpass cutoff in Hz shaping the noise burst. */
      cutoff: number;
      start: number;
      duration: number;
      gain: number;
    };

/** A declarative sound: a set of voices plus whether it should loop (steady
 * tones like the dial/busy tone and the ringing bell repeat until stopped). */
export interface SoundSpec {
  /** The voices that make up the cue, mixed together. */
  voices: SoundVoice[];
  /** When true the player repeats the cue on a cadence until `stop()`; used for
   * sustained signals (dial tone, busy tone, ringing bell). One-shot cues
   * (clunks, clicks, the beep) are false. */
  loop: boolean;
  /** For looped cues, the seconds between repeats. Ignored when `loop` is
   * false. */
  loopEvery?: number;
}

// A gentle eerie detune applied to tonal cues so they sit slightly "wrong"
// against the pure retro tone without sounding broken.
const EERIE_DETUNE = 8;

/* ------------------------------------------------------------------------- *
 * Electromechanical bell (PR-G4 / D-PR-G4)
 *
 * A real landline bell is a clapper hammering two metal gongs about 20 times a
 * second for 2 seconds, then 4 seconds of silence. Each strike excites a few
 * bright, inharmonic partials that ring and decay naturally, plus a short
 * metallic click from the hammer. The RING spec is generated as that strike
 * train: the clapper alternates between two slightly detuned gongs, each strike
 * sounding the partial set with a fast attack and an exponential decay, mixed
 * with a short filtered-noise click.
 */

/** Seconds the bell rings in each cadence cycle. */
export const BELL_RING_SECONDS = 2;
/** Seconds of silence between ring bursts. */
export const BELL_SILENCE_SECONDS = 4;
/** Clapper strikes per second while ringing. */
export const BELL_STRIKES_PER_SECOND = 20;

// The two gongs' fundamentals, a few percent apart so alternating strikes
// beat against each other like a real twin-gong bell.
const BELL_GONG_HZ = [900, 930] as const;

// The inharmonic partials each strike excites, relative to the gong's
// fundamental. Higher partials are quieter and die away faster, as on metal.
const BELL_PARTIALS = [
  { ratio: 1, gain: 0.06, decay: 0.3 },
  { ratio: 2.76, gain: 0.035, decay: 0.2 },
  { ratio: 5.4, gain: 0.02, decay: 0.15 },
] as const;

// The hammer's click on each strike: a very short, bright noise burst.
const BELL_CLICK = { cutoff: 4000, duration: 0.006, gain: 0.08 } as const;

/** Build one ring burst: BELL_RING_SECONDS of clapper strikes alternating
 * between the two gongs. Pure, so the bell's shape is table-testable. */
function bellStrikeTrain(): SoundVoice[] {
  const voices: SoundVoice[] = [];
  const strikes = BELL_RING_SECONDS * BELL_STRIKES_PER_SECOND;
  for (let i = 0; i < strikes; i++) {
    const start = i / BELL_STRIKES_PER_SECOND;
    const gong = i % 2;
    const fundamental = BELL_GONG_HZ[gong];
    for (const partial of BELL_PARTIALS) {
      voices.push({
        kind: "tone",
        wave: "sine",
        freq: fundamental * partial.ratio,
        detune: gong === 0 ? EERIE_DETUNE : -EERIE_DETUNE,
        start,
        duration: partial.decay,
        gain: partial.gain,
      });
    }
    voices.push({ kind: "noise", start, ...BELL_CLICK });
  }
  return voices;
}

/**
 * The pure event -> SoundSpec mapping. Total over every SoundEvent so it can be
 * table-tested exhaustively. The specs are hand-tuned to classic telephony:
 *  - dial/busy tones are the North-American 350/440 Hz and 480/620 Hz pairs;
 *  - the bell is a synthesized electromechanical twin-gong strike train;
 *  - clunks/clicks are short lowpassed noise transients;
 *  - the machine beep is the familiar ~1 kHz tone.
 * Each tonal cue carries a light eerie detune / decay tail.
 */
const SOUND_SPEC: Record<SoundEvent, SoundSpec> = {
  // Electromechanical bell (PR-G4): one 2s burst of ~20 Hz clapper strikes,
  // repeated every 6s (2s ringing, 4s silent) like a real landline.
  RING: {
    voices: bellStrikeTrain(),
    loop: true,
    loopEvery: BELL_RING_SECONDS + BELL_SILENCE_SECONDS,
  },
  // Dial tone: the 350 + 440 Hz pair, played as a CONTINUOUS, flat, gapless
  // held tone while off-hook with nothing dialed (PR-C5). It is NOT looped — a
  // held tone sustains on its own via `createHeldTonePlayer` (see
  // DIAL_TONE_FREQS) rather than a decaying blip re-triggered every ~1s (which
  // produced audible dings). This spec is retained as the declarative record of
  // the dial tone's voices; HomeScreen plays it through the held-tone primitive
  // so it never re-triggers. A subtle detune gives the eerie tint.
  DIAL_TONE: {
    voices: [
      {
        kind: "tone",
        wave: "sine",
        freq: 350,
        detune: EERIE_DETUNE,
        start: 0,
        duration: 1.1,
        gain: 0.12,
      },
      {
        kind: "tone",
        wave: "sine",
        freq: 440,
        detune: EERIE_DETUNE,
        start: 0,
        duration: 1.1,
        gain: 0.12,
      },
    ],
    loop: false,
  },
  // Off-hook receiver-lift: a short low noise clunk.
  OFF_HOOK: {
    voices: [
      { kind: "noise", cutoff: 500, start: 0, duration: 0.09, gain: 0.35 },
    ],
    loop: false,
  },
  // Handset-lift pickup: a clunk plus a tiny upward blip so answering feels
  // "live" (Req 7.3).
  PICKUP: {
    voices: [
      { kind: "noise", cutoff: 600, start: 0, duration: 0.08, gain: 0.3 },
      {
        kind: "tone",
        wave: "triangle",
        freq: 520,
        detune: EERIE_DETUNE,
        start: 0.05,
        duration: 0.12,
        gain: 0.1,
      },
    ],
    loop: false,
  },
  // Connect blip: a short rising two-tone chirp when the call goes Active.
  CONNECT: {
    voices: [
      {
        kind: "tone",
        wave: "sine",
        freq: 660,
        detune: 0,
        start: 0,
        duration: 0.1,
        gain: 0.12,
      },
      {
        kind: "tone",
        wave: "sine",
        freq: 880,
        detune: EERIE_DETUNE,
        start: 0.1,
        duration: 0.12,
        gain: 0.12,
      },
    ],
    loop: false,
  },
  // Busy tone: the 480 + 620 Hz pair in the classic fast on/off cadence,
  // realized as short looped bursts (Req 11.3).
  BUSY: {
    voices: [
      {
        kind: "tone",
        wave: "sine",
        freq: 480,
        detune: EERIE_DETUNE,
        start: 0,
        duration: 0.25,
        gain: 0.14,
      },
      {
        kind: "tone",
        wave: "sine",
        freq: 620,
        detune: -EERIE_DETUNE,
        start: 0,
        duration: 0.25,
        gain: 0.14,
      },
    ],
    loop: true,
    loopEvery: 0.5,
  },
  // Receiver-down hangup: a heavier, lower clunk than the lift (Req 7.4).
  HANGUP: {
    voices: [
      { kind: "noise", cutoff: 350, start: 0, duration: 0.12, gain: 0.4 },
      { kind: "noise", cutoff: 220, start: 0.06, duration: 0.1, gain: 0.3 },
    ],
    loop: false,
  },
  // Answering-machine beep: the familiar ~1 kHz tone the caller hears before
  // leaving a message (Req 14.2 flavor; cue only).
  MACHINE_BEEP: {
    voices: [
      {
        kind: "tone",
        wave: "sine",
        freq: 1000,
        detune: EERIE_DETUNE,
        start: 0,
        duration: 0.35,
        gain: 0.16,
      },
    ],
    loop: false,
  },
  // Tape click: a very short, bright noise tick for play/delete affordances.
  TAPE_CLICK: {
    voices: [
      { kind: "noise", cutoff: 2600, start: 0, duration: 0.03, gain: 0.3 },
    ],
    loop: false,
  },
};

/**
 * soundSpecFor maps a sound event to its declarative SoundSpec. Pure and total
 * over every SoundEvent so the whole sound design can be table-tested with no
 * audio backend.
 */
export function soundSpecFor(event: SoundEvent): SoundSpec {
  return SOUND_SPEC[event];
}

/**
 * transitionSoundFor maps a handset transition to the sound event it plays.
 * Preserved from the original scaffold (HomeScreen calls through
 * `createTransitionSoundPlayer`); PICKUP/HANGUP/BUSY are events in their own
 * right now, so this is the identity on the transition subset.
 */
export function transitionSoundFor(transition: HandsetTransition): SoundEvent {
  return transition;
}

/** A handle to an in-flight (possibly looping) sound. `stop()` halts it; it is
 * always safe to call, including after the sound has already ended. */
export interface SoundHandle {
  stop: () => void;
}

/** Plays a sound event and returns a handle to stop it (relevant for looped
 * cues like the bell / dial tone / busy tone). Injected so tests assert the cue
 * without real audio. */
export type SoundPlayer = (event: SoundEvent) => SoundHandle;

/** A no-op handle for when there is nothing to stop (no audio backend, blocked
 * autoplay, or a one-shot that already finished). */
const NOOP_HANDLE: SoundHandle = { stop: () => undefined };

/**
 * createTransitionSoundPlayer returns a function that plays the correct sound
 * for a handset transition. The low-level player is injected (defaulting to the
 * Web Audio player) so the transition wiring stays testable and the browser
 * still gets real audio. Preserves the original scaffold's signature.
 */
export function createTransitionSoundPlayer(
  play: SoundPlayer = browserSoundPlayer(),
): (transition: HandsetTransition) => void {
  return (transition: HandsetTransition) => {
    play(transitionSoundFor(transition));
  };
}

/**
 * browserSoundPlayer realizes a SoundSpec through a shared AudioContext,
 * synthesizing every voice with oscillators / filtered noise and per-voice gain
 * envelopes. It is a guarded no-op when Web Audio is unavailable (jsdom under
 * test) or when context creation / autoplay is blocked, so a blocked sound
 * never breaks the call flow. Looped cues repeat on their cadence until the
 * returned handle's `stop()` is called.
 */
export function browserSoundPlayer(): SoundPlayer {
  const Ctx = resolveAudioContext();
  if (!Ctx) {
    // No Web Audio backend: every cue is a silent no-op.
    return () => NOOP_HANDLE;
  }

  // One shared context for the app's lifetime so we don't leak a context per
  // cue. Created lazily on the first real play so construction failures (rare)
  // degrade to silence.
  let ctx: AudioContext | null = null;
  const ensureCtx = (): AudioContext | null => {
    if (ctx) {
      return ctx;
    }
    try {
      ctx = new Ctx();
      return ctx;
    } catch {
      return null;
    }
  };

  return (event: SoundEvent): SoundHandle => {
    const audio = ensureCtx();
    if (!audio) {
      return NOOP_HANDLE;
    }
    // Resuming is best-effort: if autoplay policy blocks it the cue is simply
    // inaudible, which is acceptable (graceful degradation).
    void audio.resume?.().catch?.(() => undefined);

    const spec = soundSpecFor(event);
    let stopped = false;
    let timer: ReturnType<typeof setInterval> | null = null;

    const fireOnce = () => {
      if (stopped) {
        return;
      }
      try {
        renderSpec(audio, spec);
      } catch {
        // A transient synthesis failure must never throw into the call flow.
      }
    };

    fireOnce();
    if (spec.loop) {
      const everyMs = Math.max(1, (spec.loopEvery ?? 1) * 1000);
      timer = setInterval(fireOnce, everyMs);
    }

    return {
      stop: () => {
        stopped = true;
        if (timer !== null) {
          clearInterval(timer);
          timer = null;
        }
      },
    };
  };
}

/**
 * createOneShotSoundPlayer returns a player that synthesizes EXACTLY ONE pass of
 * a cue, ignoring the spec's loop flag. The mechanical bell owns its own ring
 * cadence (it drives the visual animation on the same interval), so it wants a
 * single clang per call rather than a self-looping handle. Guarded the same way
 * as `browserSoundPlayer`: a no-op when Web Audio is unavailable or blocked.
 */
export function createOneShotSoundPlayer(): (event: SoundEvent) => void {
  const Ctx = resolveAudioContext();
  if (!Ctx) {
    return () => undefined;
  }
  let ctx: AudioContext | null = null;
  return (event: SoundEvent) => {
    if (!ctx) {
      try {
        ctx = new Ctx();
      } catch {
        return;
      }
    }
    void ctx.resume?.().catch?.(() => undefined);
    try {
      renderSpec(ctx, soundSpecFor(event));
    } catch {
      // A transient synthesis failure must never throw into the UI.
    }
  };
}

/** Resolve the AudioContext constructor, tolerating the webkit-prefixed form
 * and non-browser environments. Returns undefined when Web Audio is
 * unavailable. */
function resolveAudioContext(): typeof AudioContext | undefined {
  if (typeof window === "undefined") {
    return undefined;
  }
  return (
    window.AudioContext ??
    (window as unknown as { webkitAudioContext?: typeof AudioContext })
      .webkitAudioContext
  );
}

/** Synthesize and schedule one pass of a SoundSpec on the given context. */
function renderSpec(ctx: AudioContext, spec: SoundSpec): void {
  const now = ctx.currentTime;
  for (const voice of spec.voices) {
    if (voice.kind === "tone") {
      renderTone(ctx, voice, now);
    } else {
      renderNoise(ctx, voice, now);
    }
  }
}

/** Schedule a pitched oscillator voice with a quick attack and an exponential
 * decay tail (the soft "eerie" decay). */
function renderTone(
  ctx: AudioContext,
  voice: Extract<SoundVoice, { kind: "tone" }>,
  now: number,
): void {
  const osc = ctx.createOscillator();
  const gain = ctx.createGain();
  osc.type = voice.wave;
  osc.frequency.value = voice.freq;
  osc.detune.value = voice.detune;
  const t0 = now + voice.start;
  const t1 = t0 + voice.duration;
  gain.gain.setValueAtTime(0.0001, t0);
  gain.gain.exponentialRampToValueAtTime(voice.gain, t0 + 0.01);
  gain.gain.exponentialRampToValueAtTime(0.0001, t1);
  osc.connect(gain).connect(ctx.destination);
  osc.start(t0);
  osc.stop(t1 + 0.02);
}

/** Schedule a filtered white-noise burst voice (clunks, clicks, bell
 * transients) with a fast percussive envelope. */
function renderNoise(
  ctx: AudioContext,
  voice: Extract<SoundVoice, { kind: "noise" }>,
  now: number,
): void {
  const frames = Math.max(1, Math.floor(ctx.sampleRate * voice.duration));
  const buffer = ctx.createBuffer(1, frames, ctx.sampleRate);
  const data = buffer.getChannelData(0);
  for (let i = 0; i < frames; i++) {
    data[i] = Math.random() * 2 - 1;
  }
  const src = ctx.createBufferSource();
  src.buffer = buffer;
  const filter = ctx.createBiquadFilter();
  filter.type = "lowpass";
  filter.frequency.value = voice.cutoff;
  const gain = ctx.createGain();
  const t0 = now + voice.start;
  const t1 = t0 + voice.duration;
  gain.gain.setValueAtTime(voice.gain, t0);
  gain.gain.exponentialRampToValueAtTime(0.0001, t1);
  src.connect(filter).connect(gain).connect(ctx.destination);
  src.start(t0);
  src.stop(t1 + 0.02);
}

/* ------------------------------------------------------------------------- *
 * DTMF press-and-hold tones (PR-B6 / D-PR-B6)
 *
 * A real touch-tone phone sounds each key as a HELD, steady dual-tone for as
 * long as the key is down — not a one-shot blip. This section adds that
 * sustained primitive on top of the shared Web Audio engine:
 *
 *   - `dtmfToneFor(key)` is a PURE mapping from a dial-pad key (0-9, *, #) to
 *     its DTMF frequency pair, so the per-key pitch table is exhaustively
 *     table-testable with no audio backend. These are the authentic North
 *     American DTMF frequencies: a low (row) tone paired with a high (column)
 *     tone, which is what makes each key sound distinct.
 *   - `createDtmfPlayer()` returns a `{ start(key), stop() }` handle that runs
 *     the two oscillators CONTINUOUSLY (no decay envelope — it's held, not a
 *     blip) until `stop()`. It holds ONE active tone at a time: starting a new
 *     key stops the prior one. It is guarded for no-WebAudio (jsdom/tests) the
 *     same way the rest of the engine is, so `start`/`stop` are safe no-ops.
 */

/** The twelve dial-pad keys that produce a DTMF tone. */
export type DtmfKey =
  "0" | "1" | "2" | "3" | "4" | "5" | "6" | "7" | "8" | "9" | "*" | "#";

/** A DTMF tone: the low (row) + high (column) frequency pair, in Hz. Playing
 * the two together is what gives each key its distinctive touch-tone pitch. */
export interface DtmfTone {
  /** Row (low-group) frequency in Hz: one of 697/770/852/941. */
  low: number;
  /** Column (high-group) frequency in Hz: one of 1209/1336/1477. */
  high: number;
}

// The standard DTMF keypad frequency grid. Rows are the low group, columns the
// high group; each key is the intersection of its row and column tone.
const DTMF_LOW_HZ = [697, 770, 852, 941] as const;
const DTMF_HIGH_HZ = [1209, 1336, 1477] as const;

// Key -> [rowIndex, colIndex] into the frequency grid above, matching a real
// phone's layout (1 2 3 / 4 5 6 / 7 8 9 / * 0 #).
const DTMF_GRID: Record<DtmfKey, readonly [number, number]> = {
  "1": [0, 0],
  "2": [0, 1],
  "3": [0, 2],
  "4": [1, 0],
  "5": [1, 1],
  "6": [1, 2],
  "7": [2, 0],
  "8": [2, 1],
  "9": [2, 2],
  "*": [3, 0],
  "0": [3, 1],
  "#": [3, 2],
};

/**
 * dtmfToneFor maps a dial-pad key to its DTMF frequency pair. Pure and total
 * over the twelve keys so the per-key pitch table can be table-tested with no
 * audio backend. Each key yields a distinct low/high pair (the authentic
 * touch-tone grid), so no two keys sound alike.
 */
export function dtmfToneFor(key: DtmfKey): DtmfTone {
  const [row, col] = DTMF_GRID[key];
  return { low: DTMF_LOW_HZ[row], high: DTMF_HIGH_HZ[col] };
}

/** A press-and-hold DTMF player. `start(key)` begins a steady dual-tone for
 * that key (stopping any tone already sounding); `stop()` ends the current
 * tone. Both are always safe to call, including with no audio backend and when
 * nothing is currently playing. */
export interface DtmfPlayer {
  /** Begin holding `key`'s DTMF tone, replacing any tone already playing. */
  start: (key: DtmfKey) => void;
  /** Stop the current tone, if any. Idempotent. */
  stop: () => void;
}

/** A DtmfPlayer that does nothing — used when Web Audio is unavailable so the
 * dial pad's press/hold wiring is a safe no-op under jsdom/tests. */
const NOOP_DTMF_PLAYER: DtmfPlayer = {
  start: () => undefined,
  stop: () => undefined,
};

/**
 * createDtmfPlayer builds a press-and-hold DTMF player on the shared Web Audio
 * engine. It keeps ONE active tone at a time: each `start` stops the previous
 * tone before sounding the new key, and both oscillators run continuously (a
 * flat gain, no decay tail) until `stop()` — a held tone, not a blip.
 *
 * Guarded exactly like the rest of the engine: when Web Audio is unavailable
 * (jsdom under test) or context construction fails, it returns a no-op player
 * so `start`/`stop` never throw and the dial pad still works silently.
 */
export function createDtmfPlayer(): DtmfPlayer {
  const Ctx = resolveAudioContext();
  if (!Ctx) {
    return NOOP_DTMF_PLAYER;
  }

  // One shared context, created lazily on the first real `start` so a
  // construction failure degrades to silence rather than throwing.
  let ctx: AudioContext | null = null;
  const ensureCtx = (): AudioContext | null => {
    if (ctx) {
      return ctx;
    }
    try {
      ctx = new Ctx();
      return ctx;
    } catch {
      return null;
    }
  };

  // The currently-held voices (two oscillators + their summed gain), or null
  // when nothing is sounding. Held so a new `start` or an explicit `stop` can
  // tear the prior tone down — a tone can never get stuck on.
  let active: { oscillators: OscillatorNode[]; gain: GainNode } | null = null;

  const stop = (): void => {
    if (!active) {
      return;
    }
    const { oscillators, gain } = active;
    active = null;
    try {
      const audio = ctx;
      // A tiny gain ramp to zero avoids an audible click when releasing the
      // key; then stop and disconnect the oscillators.
      if (audio) {
        const t = audio.currentTime;
        gain.gain.cancelScheduledValues(t);
        gain.gain.setValueAtTime(gain.gain.value, t);
        gain.gain.exponentialRampToValueAtTime(0.0001, t + 0.02);
      }
      for (const osc of oscillators) {
        try {
          osc.stop();
        } catch {
          // Already stopped — ignore.
        }
        try {
          osc.disconnect();
        } catch {
          // Already disconnected — ignore.
        }
      }
      try {
        gain.disconnect();
      } catch {
        // Already disconnected — ignore.
      }
    } catch {
      // Tearing down a tone must never throw into the UI.
    }
  };

  const start = (key: DtmfKey): void => {
    const audio = ensureCtx();
    if (!audio) {
      return;
    }
    // One tone at a time: release whatever is currently held first.
    stop();
    void audio.resume?.().catch?.(() => undefined);
    try {
      const { low, high } = dtmfToneFor(key);
      const gain = audio.createGain();
      // A flat, steady gain — the tone is HELD, so there is no decay envelope.
      gain.gain.setValueAtTime(0.0001, audio.currentTime);
      gain.gain.exponentialRampToValueAtTime(0.14, audio.currentTime + 0.01);
      gain.connect(audio.destination);

      const oscillators = [low, high].map((freq) => {
        const osc = audio.createOscillator();
        osc.type = "sine";
        osc.frequency.value = freq;
        osc.connect(gain);
        osc.start();
        return osc;
      });

      active = { oscillators, gain };
    } catch {
      // A synthesis failure must never throw into the dial pad.
      active = null;
    }
  };

  return { start, stop };
}

/* ------------------------------------------------------------------------- *
 * Continuous held tone (PR-C5 / D-PR-C5)
 *
 * The dial tone must be a CONTINUOUS, flat, gapless tone ("beeeeep"), not a
 * decaying ~1.1s blip re-triggered once a second (which the looped one-shot
 * player produces, with audible dings/gaps). This section generalizes the
 * DTMF held-oscillator mechanism (from PR-B6) into a reusable primitive that
 * plays any set of frequencies as a steady, sustained tone until stopped.
 *
 *   - `createHeldTonePlayer()` returns `{ start(freqs) -> SoundHandle }`: it
 *     sounds the given frequencies together as continuous sine oscillators with
 *     a flat gain (NO decay envelope, so it never dings) and returns a handle
 *     whose `stop()` releases them with a tiny click-free ramp. The returned
 *     handle is the same `SoundHandle` shape HomeScreen already holds for the
 *     dial tone, so the start/stop lifecycle wiring is unchanged.
 *   - It is guarded for no-WebAudio (jsdom/tests) exactly like the rest of the
 *     engine: with no AudioContext, `start` returns a safe no-op handle and
 *     nothing throws.
 *
 * The classic North-American dial tone is the 350 + 440 Hz pair held
 * continuously, exposed as `DIAL_TONE_FREQS`.
 */

/** The classic North-American dial tone: a continuous 350 + 440 Hz dual-sine,
 * held flat until the member dials or hangs up (PR-C5). */
export const DIAL_TONE_FREQS: readonly number[] = [350, 440];

/** The peak gain of a held tone. Matches the DTMF hold level so the dial tone
 * sits at the same comfortable volume as the touch-tone keys. */
const HELD_TONE_GAIN = 0.12;

/** A player that sounds a flat, gapless multi-frequency tone held until
 * stopped. `start(freqs)` begins the tone and returns a `SoundHandle` whose
 * `stop()` ends it; both are always safe to call, including with no audio
 * backend and after the tone has already been stopped. */
export interface HeldTonePlayer {
  /** Begin a continuous tone at the given frequencies (Hz), returning a handle
   * to stop it. The tone is HELD (no decay) until `stop()`. */
  start: (freqs: readonly number[]) => SoundHandle;
}

/**
 * createHeldTonePlayer builds a sustained-tone player on the shared Web Audio
 * engine. `start(freqs)` runs one continuous sine oscillator per frequency
 * through a single flat gain (a quick click-free attack ramp, then a steady
 * level — no decay tail), so the tone is a gapless "beeeeep" rather than a
 * repeated blip. The returned `SoundHandle.stop()` ramps the gain to zero and
 * tears the oscillators down; it is idempotent and safe to call repeatedly.
 *
 * Guarded exactly like `createDtmfPlayer`: when Web Audio is unavailable (jsdom
 * under test) or context construction fails, `start` returns a no-op handle so
 * the dial-tone lifecycle never throws and the call flow still works silently.
 */
export function createHeldTonePlayer(): HeldTonePlayer {
  const Ctx = resolveAudioContext();
  if (!Ctx) {
    return { start: () => NOOP_HANDLE };
  }

  // One shared context, created lazily on the first real `start` so a
  // construction failure degrades to silence rather than throwing.
  let ctx: AudioContext | null = null;
  const ensureCtx = (): AudioContext | null => {
    if (ctx) {
      return ctx;
    }
    try {
      ctx = new Ctx();
      return ctx;
    } catch {
      return null;
    }
  };

  const start = (freqs: readonly number[]): SoundHandle => {
    const audio = ensureCtx();
    if (!audio) {
      return NOOP_HANDLE;
    }
    // Resuming is best-effort: if autoplay policy blocks it the tone is simply
    // inaudible, which is acceptable (graceful degradation).
    void audio.resume?.().catch?.(() => undefined);

    let oscillators: OscillatorNode[] = [];
    let gain: GainNode | null = null;
    let stopped = false;

    try {
      const g = audio.createGain();
      // A flat, steady gain — the tone is HELD, so there is no decay envelope.
      // A tiny attack ramp avoids a click when the tone starts.
      g.gain.setValueAtTime(0.0001, audio.currentTime);
      g.gain.exponentialRampToValueAtTime(
        HELD_TONE_GAIN,
        audio.currentTime + 0.01,
      );
      g.connect(audio.destination);
      gain = g;

      oscillators = freqs.map((freq) => {
        const osc = audio.createOscillator();
        osc.type = "sine";
        osc.frequency.value = freq;
        osc.connect(g);
        osc.start();
        return osc;
      });
    } catch {
      // A synthesis failure must never throw into the call flow: degrade to a
      // silent, safely-stoppable handle.
      return NOOP_HANDLE;
    }

    const stop = (): void => {
      if (stopped) {
        return;
      }
      stopped = true;
      try {
        if (gain) {
          const t = audio.currentTime;
          gain.gain.cancelScheduledValues(t);
          gain.gain.setValueAtTime(gain.gain.value, t);
          // A short release ramp avoids an audible click when stopping.
          gain.gain.exponentialRampToValueAtTime(0.0001, t + 0.02);
        }
        for (const osc of oscillators) {
          try {
            osc.stop();
          } catch {
            // Already stopped — ignore.
          }
          try {
            osc.disconnect();
          } catch {
            // Already disconnected — ignore.
          }
        }
        try {
          gain?.disconnect();
        } catch {
          // Already disconnected — ignore.
        }
      } catch {
        // Tearing down a tone must never throw into the UI.
      }
    };

    return { stop };
  };

  return { start };
}

/* ------------------------------------------------------------------------- *
 * Ringback tone (PR-G4 / D-PR-G4)
 *
 * While an outbound call rings the other home, the caller hears the North
 * American ringback: the 440 + 480 Hz pair, 2 seconds on, 4 seconds off. It is
 * built on the held-tone primitive (a flat, gapless tone) switched on and off
 * by a cadence timer, so each "on" period is a steady tone rather than a
 * decaying blip.
 */

/** The North American ringback pair, in Hz. */
export const RINGBACK_FREQS: readonly number[] = [440, 480];
/** Seconds the ringback tone sounds in each cadence cycle. */
export const RINGBACK_ON_SECONDS = 2;
/** Seconds of silence between ringback tones. */
export const RINGBACK_OFF_SECONDS = 4;

/** Plays the ringback cadence until the returned handle is stopped. */
export interface RingbackPlayer {
  /** Start the ringback cadence (tone on immediately). The returned handle's
   * `stop()` silences it and cancels the cadence; it is idempotent. */
  start: () => SoundHandle;
}

/**
 * createRingbackPlayer plays RINGBACK_FREQS through a held-tone player in the
 * 2s on / 4s off cadence. The held-tone player is injectable so tests can
 * observe the on/off switching (with fake timers) and so HomeScreen can share
 * one AudioContext with the dial tone. With no Web Audio the default held-tone
 * player is a no-op, so the ringback is silent but its timers still run and
 * stop cleanly.
 */
export function createRingbackPlayer(
  held: HeldTonePlayer = createHeldTonePlayer(),
): RingbackPlayer {
  const start = (): SoundHandle => {
    let stopped = false;
    let tone: SoundHandle | null = null;
    let timer: ReturnType<typeof setTimeout> | null = null;

    const toneOn = (): void => {
      if (stopped) {
        return;
      }
      tone = held.start(RINGBACK_FREQS);
      timer = setTimeout(toneOff, RINGBACK_ON_SECONDS * 1000);
    };

    const toneOff = (): void => {
      tone?.stop();
      tone = null;
      if (stopped) {
        return;
      }
      timer = setTimeout(toneOn, RINGBACK_OFF_SECONDS * 1000);
    };

    toneOn();

    return {
      stop: () => {
        if (stopped) {
          return;
        }
        stopped = true;
        if (timer !== null) {
          clearTimeout(timer);
          timer = null;
        }
        tone?.stop();
        tone = null;
      },
    };
  };

  return { start };
}
