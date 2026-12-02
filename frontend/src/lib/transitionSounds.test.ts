import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  BELL_RING_SECONDS,
  BELL_SILENCE_SECONDS,
  BELL_STRIKES_PER_SECOND,
  browserSoundPlayer,
  createDtmfPlayer,
  createHeldTonePlayer,
  createRingbackPlayer,
  createTransitionSoundPlayer,
  DIAL_TONE_FREQS,
  dtmfToneFor,
  RINGBACK_FREQS,
  RINGBACK_OFF_SECONDS,
  RINGBACK_ON_SECONDS,
  soundSpecFor,
  transitionSoundFor,
  type DtmfKey,
  type HandsetTransition,
  type HeldTonePlayer,
  type SoundEvent,
  type SoundVoice,
} from "./transitionSounds";

// Every sound event, so the pure-mapping tests can assert totality.
const ALL_EVENTS: SoundEvent[] = [
  "RING",
  "DIAL_TONE",
  "OFF_HOOK",
  "PICKUP",
  "CONNECT",
  "BUSY",
  "HANGUP",
  "MACHINE_BEEP",
  "TAPE_CLICK",
];

describe("soundSpecFor", () => {
  // Table-driven (it.each): every sound event resolves to a non-empty spec with
  // at least one synthesized voice. This keeps the full sound design total and
  // asset-free (Req 7.2, 7.3, 7.4).
  it.each<SoundEvent>(ALL_EVENTS)("gives %s a non-empty spec", (event) => {
    const spec = soundSpecFor(event);
    expect(spec.voices.length).toBeGreaterThan(0);
  });

  // The sustained signals (ringing bell, dial tone, busy tone) loop on a
  // cadence; the one-shot clunks/clicks/beep do not. Table-driven so the
  // looping policy is pinned per event.
  it.each<{ event: SoundEvent; loop: boolean }>([
    { event: "RING", loop: true },
    // Dial tone is now a CONTINUOUS held tone (PR-C5), no longer a looped blip,
    // so its spec is not looped — HomeScreen sustains it via the held-tone
    // primitive instead of re-triggering a decaying one-shot.
    { event: "DIAL_TONE", loop: false },
    { event: "BUSY", loop: true },
    { event: "OFF_HOOK", loop: false },
    { event: "PICKUP", loop: false },
    { event: "CONNECT", loop: false },
    { event: "HANGUP", loop: false },
    { event: "MACHINE_BEEP", loop: false },
    { event: "TAPE_CLICK", loop: false },
  ])("loops $event = $loop", ({ event, loop }) => {
    expect(soundSpecFor(event).loop).toBe(loop);
  });

  it("gives every looped spec a positive cadence", () => {
    for (const event of ALL_EVENTS) {
      const spec = soundSpecFor(event);
      if (spec.loop) {
        expect(spec.loopEvery ?? 0).toBeGreaterThan(0);
      }
    }
  });
});

describe("transitionSoundFor", () => {
  // Table-driven (it.each): each handset transition maps to exactly the right
  // sound event — pickup lifts the handset, hangup drops the receiver, a busy
  // result plays the busy tone (Req 7.3, 7.4, 11.3).
  it.each<{ transition: HandsetTransition; want: SoundEvent }>([
    { transition: "PICKUP", want: "PICKUP" },
    { transition: "HANGUP", want: "HANGUP" },
    { transition: "BUSY", want: "BUSY" },
  ])("maps $transition to the $want cue", ({ transition, want }) => {
    expect(transitionSoundFor(transition)).toBe(want);
  });
});

describe("createTransitionSoundPlayer", () => {
  // The player plays the event the selection maps to, through the injected
  // low-level player, so the pickup/hangup/busy cues fire with no real audio.
  it.each<{ transition: HandsetTransition; want: SoundEvent }>([
    { transition: "PICKUP", want: "PICKUP" },
    { transition: "HANGUP", want: "HANGUP" },
    { transition: "BUSY", want: "BUSY" },
  ])("plays the $want cue on $transition", ({ transition, want }) => {
    const play = vi.fn(() => ({ stop: vi.fn() }));
    const playTransition = createTransitionSoundPlayer(play);

    playTransition(transition);

    expect(play).toHaveBeenCalledTimes(1);
    expect(play).toHaveBeenCalledWith(want);
  });

  it("plays one cue per transition across a pickup/hangup sequence", () => {
    const play = vi.fn(() => ({ stop: vi.fn() }));
    const playTransition = createTransitionSoundPlayer(play);

    playTransition("PICKUP");
    playTransition("HANGUP");

    expect(play.mock.calls).toEqual([["PICKUP"], ["HANGUP"]]);
  });
});

// The twelve dial-pad keys that sound a DTMF tone (PR-B6).
const ALL_DTMF_KEYS: DtmfKey[] = [
  "0",
  "1",
  "2",
  "3",
  "4",
  "5",
  "6",
  "7",
  "8",
  "9",
  "*",
  "#",
];

describe("dtmfToneFor", () => {
  // Table-driven: every key resolves to a non-empty (positive-frequency) DTMF
  // pair, so the mapping is total over the twelve keys (PR-B6).
  it.each<DtmfKey>(ALL_DTMF_KEYS)("gives %s a non-empty pitch pair", (key) => {
    const tone = dtmfToneFor(key);
    expect(tone.low).toBeGreaterThan(0);
    expect(tone.high).toBeGreaterThan(0);
  });

  // Each key must sound distinct so the pad reads like a real touch-tone phone:
  // no two keys share the same (low, high) pair.
  it("maps every key to a distinct pitch pair", () => {
    const seen = new Set<string>();
    for (const key of ALL_DTMF_KEYS) {
      const { low, high } = dtmfToneFor(key);
      const signature = `${low}x${high}`;
      expect(seen.has(signature)).toBe(false);
      seen.add(signature);
    }
    expect(seen.size).toBe(ALL_DTMF_KEYS.length);
  });

  // Spot-check the authentic North American DTMF grid frequencies so the pitch
  // table is pinned to the standard (e.g. "1" = 697/1209, "5" = 770/1336).
  it.each<{ key: DtmfKey; low: number; high: number }>([
    { key: "1", low: 697, high: 1209 },
    { key: "5", low: 770, high: 1336 },
    { key: "9", low: 852, high: 1477 },
    { key: "0", low: 941, high: 1336 },
    { key: "*", low: 941, high: 1209 },
    { key: "#", low: 941, high: 1477 },
  ])("maps $key to the $low/$high Hz pair", ({ key, low, high }) => {
    expect(dtmfToneFor(key)).toEqual({ low, high });
  });
});

describe("createDtmfPlayer", () => {
  // Under jsdom there is no AudioContext, so the player degrades to a guarded
  // no-op: start/stop for any key never throw (graceful degradation when Web
  // Audio is unavailable), mirroring the rest of the engine's guard.
  it("start/stop are safe no-ops when Web Audio is unavailable", () => {
    expect(typeof AudioContext).toBe("undefined");
    const player = createDtmfPlayer();
    for (const key of ALL_DTMF_KEYS) {
      expect(() => player.start(key)).not.toThrow();
    }
    expect(() => player.stop()).not.toThrow();
    // Stopping with nothing held is also safe/idempotent.
    expect(() => player.stop()).not.toThrow();
  });
});

describe("DIAL_TONE_FREQS", () => {
  // The continuous dial tone is the classic North-American 350 + 440 Hz pair
  // (PR-C5), held flat rather than looped.
  it("is the classic 350 + 440 Hz dial-tone pair", () => {
    expect([...DIAL_TONE_FREQS]).toEqual([350, 440]);
  });

  it("matches the dial-tone spec's tone frequencies (continuous, not looped)", () => {
    const spec = soundSpecFor("DIAL_TONE");
    // The held tone is sustained on its own, so the spec must not loop.
    expect(spec.loop).toBe(false);
    const toneFreqs = spec.voices
      .filter(
        (v): v is Extract<typeof v, { kind: "tone" }> => v.kind === "tone",
      )
      .map((v) => v.freq)
      .sort((a, b) => a - b);
    expect(toneFreqs).toEqual([...DIAL_TONE_FREQS]);
  });
});

describe("createHeldTonePlayer", () => {
  // Under jsdom there is no AudioContext, so the held-tone player degrades to a
  // guarded no-op: start returns a safe, stoppable handle and never throws
  // (graceful degradation when Web Audio is unavailable), mirroring the rest of
  // the engine's guard.
  it("start returns a safe no-op handle when Web Audio is unavailable", () => {
    expect(typeof AudioContext).toBe("undefined");
    const player = createHeldTonePlayer();
    const handle = player.start(DIAL_TONE_FREQS);
    expect(() => handle.stop()).not.toThrow();
  });

  it("stop() is idempotent and safe to call repeatedly", () => {
    const player = createHeldTonePlayer();
    const handle = player.start([350, 440]);
    expect(() => {
      handle.stop();
      handle.stop();
      handle.stop();
    }).not.toThrow();
  });

  // The held tone is a sustained primitive, NOT the looped one-shot player:
  // start yields a single handle (held until stopped) rather than scheduling a
  // repeating cadence. Table-driven over a few frequency sets so the primitive
  // is exercised with the dial-tone pair and arbitrary multi-/single-frequency
  // inputs.
  it.each<{ name: string; freqs: number[] }>([
    { name: "dial-tone pair", freqs: [350, 440] },
    { name: "single tone", freqs: [440] },
    { name: "triple tone", freqs: [350, 440, 480] },
    { name: "no frequencies", freqs: [] },
  ])("holds a single handle for the $name", ({ freqs }) => {
    const player = createHeldTonePlayer();
    const first = player.start(freqs);
    const second = player.start(freqs);
    // Each start yields its own independent, stoppable handle (held, not a
    // self-looping cadence) — starting again does not throw or leak.
    expect(() => {
      first.stop();
      second.stop();
    }).not.toThrow();
  });
});

describe("browserSoundPlayer", () => {
  // Under jsdom there is no AudioContext, so the player degrades to a guarded
  // no-op: playing any event returns a safe, stoppable handle and never throws
  // (graceful degradation when Web Audio is unavailable).
  it.each<SoundEvent>(ALL_EVENTS)(
    "returns a safe no-op handle for %s when Web Audio is unavailable",
    (event) => {
      expect(typeof AudioContext).toBe("undefined");
      const play = browserSoundPlayer();
      const handle = play(event);
      expect(() => handle.stop()).not.toThrow();
    },
  );
});

type ToneVoice = Extract<SoundVoice, { kind: "tone" }>;

describe("RING bell spec (PR-G4)", () => {
  const spec = soundSpecFor("RING");
  const tones = spec.voices.filter((v): v is ToneVoice => v.kind === "tone");
  const clicks = spec.voices.filter((v) => v.kind === "noise");
  const strikeTimes = [...new Set(spec.voices.map((v) => v.start))];

  it("repeats every 6s: 2s ringing, 4s silent", () => {
    expect(BELL_RING_SECONDS).toBe(2);
    expect(BELL_SILENCE_SECONDS).toBe(4);
    expect(spec.loop).toBe(true);
    expect(spec.loopEvery).toBe(6);
  });

  it("strikes about 20 times a second for the 2s burst", () => {
    expect(BELL_STRIKES_PER_SECOND).toBe(20);
    expect(strikeTimes).toHaveLength(40);
    expect(Math.min(...strikeTimes)).toBe(0);
    expect(Math.max(...strikeTimes)).toBeLessThan(BELL_RING_SECONDS);
    // Every strike has its hammer click.
    expect(clicks).toHaveLength(strikeTimes.length);
  });

  it("excites inharmonic partials on two slightly detuned gongs", () => {
    const fundamentals = [
      ...new Set(tones.filter((t) => t.freq < 1200).map((t) => t.freq)),
    ].sort((a, b) => a - b);
    expect(fundamentals).toHaveLength(2);
    const [low, high] = fundamentals;
    expect(low).toBeGreaterThanOrEqual(800);
    expect(high).toBeLessThanOrEqual(1000);
    // A slight detune between the gongs, a few percent at most.
    expect(high / low).toBeGreaterThan(1);
    expect(high / low).toBeLessThan(1.1);

    // The first strike's partials sit at the inharmonic ratios 1 : 2.76 : 5.4.
    const first = tones
      .filter((t) => t.start === 0)
      .map((t) => t.freq)
      .sort((a, b) => a - b);
    const ratios = first.map((f) => f / first[0]);
    expect(ratios[0]).toBe(1);
    expect(ratios[1]).toBeCloseTo(2.76);
    expect(ratios[2]).toBeCloseTo(5.4);
  });

  it("decays each partial in 150-300 ms at a sensible gain", () => {
    for (const tone of tones) {
      expect(tone.duration).toBeGreaterThanOrEqual(0.15);
      expect(tone.duration).toBeLessThanOrEqual(0.3);
    }
    // One strike's summed peak stays well under clipping.
    const strikePeak = spec.voices
      .filter((v) => v.start === 0)
      .reduce((sum, v) => sum + v.gain, 0);
    expect(strikePeak).toBeLessThan(0.3);
  });
});

describe("ringback (PR-G4)", () => {
  it("is the North American 440 + 480 Hz pair, 2s on and 4s off", () => {
    expect([...RINGBACK_FREQS]).toEqual([440, 480]);
    expect(RINGBACK_ON_SECONDS).toBe(2);
    expect(RINGBACK_OFF_SECONDS).toBe(4);
  });

  describe("createRingbackPlayer", () => {
    beforeEach(() => {
      vi.useFakeTimers();
    });
    afterEach(() => {
      vi.useRealTimers();
    });

    /** A held-tone player that records each tone it starts and stops. */
    function recordingHeldTone() {
      const tones: {
        freqs: readonly number[];
        stop: ReturnType<typeof vi.fn>;
      }[] = [];
      const held: HeldTonePlayer = {
        start: (freqs) => {
          const tone = { freqs, stop: vi.fn() };
          tones.push(tone);
          return { stop: tone.stop };
        },
      };
      return { held, tones };
    }

    it("plays the tone for 2s, rests 4s, and repeats", () => {
      const { held, tones } = recordingHeldTone();
      createRingbackPlayer(held).start();

      // On immediately with the ringback pair.
      expect(tones).toHaveLength(1);
      expect([...tones[0].freqs]).toEqual([440, 480]);

      // Off at 2s.
      vi.advanceTimersByTime(1999);
      expect(tones[0].stop).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1);
      expect(tones[0].stop).toHaveBeenCalledTimes(1);

      // Silent until 6s, then on again.
      vi.advanceTimersByTime(3999);
      expect(tones).toHaveLength(1);
      vi.advanceTimersByTime(1);
      expect(tones).toHaveLength(2);
    });

    it("stop() silences the tone and cancels the cadence", () => {
      const { held, tones } = recordingHeldTone();
      const handle = createRingbackPlayer(held).start();

      vi.advanceTimersByTime(1000);
      handle.stop();
      handle.stop();
      expect(tones[0].stop).toHaveBeenCalledTimes(1);

      vi.advanceTimersByTime(60_000);
      expect(tones).toHaveLength(1);
    });

    it("stop() during the silent gap keeps it silent", () => {
      const { held, tones } = recordingHeldTone();
      const handle = createRingbackPlayer(held).start();

      vi.advanceTimersByTime(3000);
      handle.stop();
      vi.advanceTimersByTime(60_000);
      expect(tones).toHaveLength(1);
    });

    it("is a safe no-op when Web Audio is unavailable", () => {
      expect(typeof AudioContext).toBe("undefined");
      const handle = createRingbackPlayer().start();
      vi.advanceTimersByTime(7000);
      expect(() => handle.stop()).not.toThrow();
    });
  });
});
