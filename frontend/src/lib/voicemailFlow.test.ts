import { describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import {
  BEEP_MS,
  createVoicemailFlow,
  DEFAULT_VOICEMAIL_PROMPT,
  NOTICE_MS,
  type VoicemailDeps,
  type VoicemailState,
} from "./voicemailFlow";
import {
  fakeRecorder,
  machineAnswered,
  voicemailFakes,
} from "./voicemailTestKit";

// The caller-side leave-a-message flow (PR-F6), driven with fake media and a
// manual clock: greeting or prompt, then the beep, then recording, then one
// upload on hangup or at the max length.

function setup(over: Partial<VoicemailDeps> = {}) {
  const fakes = voicemailFakes(over);
  const states: VoicemailState[] = [];
  const flow = createVoicemailFlow(fakes.deps, (s) => states.push(s));
  const last = (): VoicemailState => states[states.length - 1];
  return { ...fakes, flow, states, last };
}

/** Run a flow with no greeting and no speech straight into recording. */
async function startRecording(t: ReturnType<typeof setup>, maxSeconds = 120) {
  t.flow.start(machineAnswered({ hasGreeting: false, maxSeconds }));
  t.prompt.finish();
  await t.clock.advance(BEEP_MS);
  expect(t.last()).toEqual({
    phase: "recording",
    toHome: 10002,
    secondsLeft: maxSeconds,
  });
}

describe("voicemail flow: before recording", () => {
  it("fetches and plays the greeting, then beeps, then records", async () => {
    const t = setup();
    t.flow.start(machineAnswered());
    expect(t.last()).toEqual({ phase: "greeting", toHome: 10002 });
    await t.clock.flush();

    expect(t.deps.fetchGreeting).toHaveBeenCalledWith("tok-123");
    expect(t.deps.playClip).toHaveBeenCalledTimes(1);
    expect(t.deps.speak).not.toHaveBeenCalled();
    expect(t.deps.playBeep).not.toHaveBeenCalled();

    t.greeting.finish();
    await t.clock.flush();
    expect(t.last()).toEqual({ phase: "beep", toHome: 10002 });
    expect(t.deps.playBeep).toHaveBeenCalledTimes(1);
    // The mic does not open, let alone record, until the beep has played.
    expect(t.deps.createRecorder).not.toHaveBeenCalled();
    await t.clock.advance(BEEP_MS - 1);
    expect(t.recorder.start).not.toHaveBeenCalled();

    await t.clock.advance(1);
    expect(t.recorder.start).toHaveBeenCalledTimes(1);
    expect(t.log).toEqual(["greeting", "beep", "record"]);
    expect(t.last()).toEqual({
      phase: "recording",
      toHome: 10002,
      secondsLeft: 120,
    });
  });

  it("falls back to the default prompt when the greeting fetch fails", async () => {
    const t = setup({
      fetchGreeting: vi.fn(async () => {
        throw new ApiError(410, "gone");
      }),
    });
    t.flow.start(machineAnswered());
    await t.clock.flush();
    expect(t.deps.playClip).not.toHaveBeenCalled();
    expect(t.deps.speak).toHaveBeenCalledWith(DEFAULT_VOICEMAIL_PROMPT);

    t.prompt.finish();
    await t.clock.advance(BEEP_MS);
    expect(t.log).toEqual(["prompt", "beep", "record"]);
  });

  it("falls back to the default prompt when the home has no greeting (404)", async () => {
    const t = setup({ fetchGreeting: vi.fn(async () => null) });
    t.flow.start(machineAnswered());
    await t.clock.flush();
    expect(t.deps.speak).toHaveBeenCalledTimes(1);
  });

  it("falls back to the default prompt when greeting playback fails", async () => {
    const t = setup();
    t.flow.start(machineAnswered());
    await t.clock.flush();
    t.greeting.fail();
    await t.clock.flush();
    expect(t.log).toEqual(["greeting", "prompt"]);
  });

  it("plays the default prompt without fetching when there is no greeting", async () => {
    const t = setup();
    t.flow.start(machineAnswered({ hasGreeting: false }));
    await t.clock.flush();
    expect(t.deps.fetchGreeting).not.toHaveBeenCalled();
    expect(t.deps.speak).toHaveBeenCalledWith(DEFAULT_VOICEMAIL_PROMPT);
    expect(t.deps.playBeep).not.toHaveBeenCalled();

    t.prompt.finish();
    await t.clock.advance(BEEP_MS);
    expect(t.log).toEqual(["prompt", "beep", "record"]);
  });

  it("goes straight to the beep when speech is unavailable", async () => {
    const t = setup({ speak: vi.fn(() => null) });
    t.flow.start(machineAnswered({ hasGreeting: false }));
    await t.clock.flush();
    expect(t.last()).toEqual({ phase: "beep", toHome: 10002 });
    await t.clock.advance(BEEP_MS);
    expect(t.log).toEqual(["beep", "record"]);
  });
});

describe("voicemail flow: recording and upload", () => {
  it("counts down while recording", async () => {
    const t = setup();
    await startRecording(t);
    await t.clock.advance(5_000);
    expect(t.last()).toEqual({
      phase: "recording",
      toHome: 10002,
      secondsLeft: 115,
    });
  });

  it("hangup stops, releases the mic, and uploads exactly once", async () => {
    const t = setup();
    await startRecording(t);
    await t.clock.advance(7_500);

    t.flow.hangUp();
    t.flow.hangUp();
    expect(t.last()).toEqual({ phase: "uploading", toHome: 10002 });
    await t.clock.flush();

    expect(t.recorder.stop).toHaveBeenCalledTimes(1);
    expect(t.recorder.release).toHaveBeenCalled();
    expect(t.deps.upload).toHaveBeenCalledTimes(1);
    const [token, clip, duration] = vi.mocked(t.deps.upload).mock.calls[0];
    expect(token).toBe("tok-123");
    expect(clip.type).toBe("audio/webm;codecs=opus");
    expect(duration).toBeCloseTo(7.5);
    expect(t.last()).toEqual({ phase: "sent", toHome: 10002 });

    // The notice is brief; then the panel clears and nothing else runs.
    await t.clock.advance(NOTICE_MS);
    expect(t.last()).toEqual({ phase: "idle" });
    expect(t.clock.pending()).toBe(0);
    expect(t.deps.upload).toHaveBeenCalledTimes(1);
  });

  it("uses the recorder's actual mime type for the upload", async () => {
    const recorder = fakeRecorder("audio/ogg;codecs=opus");
    const t = setup({ createRecorder: vi.fn(async () => recorder) });
    await startRecording(t);
    t.flow.hangUp();
    await t.clock.flush();
    expect(vi.mocked(t.deps.upload).mock.calls[0][1].type).toBe(
      "audio/ogg;codecs=opus",
    );
  });

  it("auto-stops and uploads at the max length", async () => {
    const t = setup();
    await startRecording(t, 30);
    await t.clock.advance(29_000);
    expect(t.deps.upload).not.toHaveBeenCalled();

    await t.clock.advance(1_000);
    expect(t.recorder.stop).toHaveBeenCalledTimes(1);
    expect(t.recorder.release).toHaveBeenCalled();
    expect(t.deps.upload).toHaveBeenCalledTimes(1);
    expect(vi.mocked(t.deps.upload).mock.calls[0][2]).toBe(30);
    expect(t.last()).toEqual({ phase: "sent", toHome: 10002 });

    // A hangup after the auto-stop doesn't upload again.
    t.flow.hangUp();
    await t.clock.flush();
    expect(t.deps.upload).toHaveBeenCalledTimes(1);
  });

  it("shows the failure notice when the upload is refused", async () => {
    const t = setup({
      upload: vi.fn(async () => {
        throw new ApiError(410, "voicemail expired or already used");
      }),
    });
    await startRecording(t);
    t.flow.hangUp();
    await t.clock.flush();
    // A 4xx is final: no retry.
    expect(t.deps.upload).toHaveBeenCalledTimes(1);
    expect(t.last()).toEqual({ phase: "failed", toHome: 10002 });
    expect(t.recorder.release).toHaveBeenCalled();
    await t.clock.advance(NOTICE_MS);
    expect(t.last()).toEqual({ phase: "idle" });
  });

  it("retries once after a failed save (500)", async () => {
    const upload = vi
      .fn<VoicemailDeps["upload"]>()
      .mockRejectedValueOnce(new ApiError(500, "could not save message"))
      .mockResolvedValueOnce(undefined);
    const t = setup({ upload });
    await startRecording(t);
    t.flow.hangUp();
    await t.clock.flush();
    expect(upload).toHaveBeenCalledTimes(2);
    expect(t.last()).toEqual({ phase: "sent", toHome: 10002 });
  });
});

describe("voicemail flow: abandoned and cancelled", () => {
  it("hangup during the greeting stops playback and uploads nothing", async () => {
    const t = setup();
    t.flow.start(machineAnswered());
    await t.clock.flush();
    t.flow.hangUp();
    expect(t.greeting.stop).toHaveBeenCalled();
    expect(t.last()).toEqual({ phase: "idle" });

    await t.clock.advance(120_000);
    expect(t.deps.playBeep).not.toHaveBeenCalled();
    expect(t.deps.createRecorder).not.toHaveBeenCalled();
    expect(t.deps.upload).not.toHaveBeenCalled();
  });

  it("hangup during the beep uploads nothing and never opens the mic", async () => {
    const t = setup({ speak: vi.fn(() => null) });
    t.flow.start(machineAnswered({ hasGreeting: false }));
    await t.clock.flush();
    expect(t.last()).toEqual({ phase: "beep", toHome: 10002 });

    t.flow.hangUp();
    expect(t.beep.stop).toHaveBeenCalled();
    await t.clock.advance(BEEP_MS * 2);
    expect(t.deps.createRecorder).not.toHaveBeenCalled();
    expect(t.deps.upload).not.toHaveBeenCalled();
    expect(t.last()).toEqual({ phase: "idle" });
  });

  it("releases a mic that finishes opening after the caller hung up", async () => {
    const recorder = fakeRecorder();
    let resolveRecorder: (r: typeof recorder) => void = () => undefined;
    const t = setup({
      speak: vi.fn(() => null),
      createRecorder: vi.fn(
        () =>
          new Promise<typeof recorder>((resolve) => {
            resolveRecorder = resolve;
          }),
      ),
    });
    t.flow.start(machineAnswered({ hasGreeting: false }));
    await t.clock.advance(BEEP_MS);
    expect(t.deps.createRecorder).toHaveBeenCalledTimes(1);

    t.flow.hangUp();
    resolveRecorder(recorder);
    await t.clock.flush();
    expect(recorder.start).not.toHaveBeenCalled();
    expect(recorder.release).toHaveBeenCalledTimes(1);
    expect(t.deps.upload).not.toHaveBeenCalled();
  });

  it("dispose while recording releases the mic and uploads nothing", async () => {
    const t = setup();
    await startRecording(t);
    const before = t.states.length;
    t.flow.dispose();
    expect(t.recorder.release).toHaveBeenCalled();
    await t.clock.advance(200_000);
    expect(t.deps.upload).not.toHaveBeenCalled();
    expect(t.clock.pending()).toBe(0);
    // No state is reported after dispose.
    expect(t.states.length).toBe(before);
  });

  it("dispose during the greeting stops playback", async () => {
    const t = setup();
    t.flow.start(machineAnswered());
    await t.clock.flush();
    t.flow.dispose();
    expect(t.greeting.stop).toHaveBeenCalled();
    expect(t.clock.pending()).toBe(0);
  });

  it("a second MACHINE_ANSWERED replaces an active recording cleanly", async () => {
    const first = fakeRecorder();
    const second = fakeRecorder();
    const createRecorder = vi
      .fn<VoicemailDeps["createRecorder"]>()
      .mockResolvedValueOnce(first)
      .mockResolvedValueOnce(second);
    const t = setup({ createRecorder, speak: vi.fn(() => null) });
    t.flow.start(machineAnswered({ hasGreeting: false }));
    await t.clock.advance(BEEP_MS);
    expect(first.start).toHaveBeenCalled();

    t.flow.start(
      machineAnswered({ token: "tok-2", toHome: 10003, hasGreeting: false }),
    );
    expect(first.release).toHaveBeenCalled();
    await t.clock.advance(BEEP_MS);
    expect(second.start).toHaveBeenCalled();
    expect(t.last()).toEqual({
      phase: "recording",
      toHome: 10003,
      secondsLeft: 120,
    });

    t.flow.hangUp();
    await t.clock.flush();
    expect(t.deps.upload).toHaveBeenCalledTimes(1);
    expect(vi.mocked(t.deps.upload).mock.calls[0][0]).toBe("tok-2");
  });
});

describe("voicemail flow: mic unavailable", () => {
  it("records nothing when the page can't use the mic", async () => {
    const t = setup({ micStatus: () => "insecure-origin" });
    t.flow.start(machineAnswered());
    expect(t.last()).toEqual({ phase: "micUnavailable", toHome: 10002 });
    await t.clock.advance(200_000);
    expect(t.deps.fetchGreeting).not.toHaveBeenCalled();
    expect(t.deps.createRecorder).not.toHaveBeenCalled();
    expect(t.deps.upload).not.toHaveBeenCalled();

    // The notice stays until the caller hangs up.
    t.flow.hangUp();
    expect(t.last()).toEqual({ phase: "idle" });
  });

  it("shows the mic notice when the recorder can't open the mic", async () => {
    const t = setup({
      speak: vi.fn(() => null),
      createRecorder: vi.fn(async () => {
        throw new DOMException("denied", "NotAllowedError");
      }),
    });
    t.flow.start(machineAnswered({ hasGreeting: false }));
    await t.clock.advance(BEEP_MS);
    expect(t.last()).toEqual({ phase: "micUnavailable", toHome: 10002 });
    expect(t.deps.upload).not.toHaveBeenCalled();
  });
});
