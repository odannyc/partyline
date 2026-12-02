import { describe, expect, it, vi } from "vitest";
import {
  createBrowserRecorder,
  pickRecorderMimeType,
  type RecorderEnv,
} from "./voicemailMedia";

type RecorderOptions = ConstructorParameters<typeof MediaRecorder>[1];

// The MediaRecorder-backed voicemail recorder (PR-F6), run against a fake
// MediaRecorder and a fake mic stream.

describe("pickRecorderMimeType", () => {
  it.each([
    {
      supported: ["audio/webm;codecs=opus", "audio/webm", "audio/mp4"],
      want: "audio/webm;codecs=opus",
    },
    { supported: ["audio/webm", "audio/ogg"], want: "audio/webm" },
    { supported: ["audio/ogg", "audio/mp4"], want: "audio/ogg" },
    { supported: ["audio/mp4"], want: "audio/mp4" },
    { supported: [] as string[], want: undefined },
  ])("prefers $want from $supported", ({ supported, want }) => {
    expect(pickRecorderMimeType((t) => supported.includes(t))).toBe(want);
  });
});

/** A fake mic stream whose tracks record stop() calls. */
function fakeStream() {
  const track = { stop: vi.fn() };
  return {
    track,
    stream: { getTracks: () => [track] } as unknown as MediaStream,
  };
}

/** A minimal MediaRecorder fake: start/stop flip state, stop emits one chunk
 * then the stop event, like the browser. */
function fakeMediaRecorderClass(supported: string[], actualType?: string) {
  const instances: FakeMediaRecorder[] = [];
  class FakeMediaRecorder {
    static isTypeSupported(t: string) {
      return supported.includes(t);
    }
    state: "inactive" | "recording" = "inactive";
    mimeType: string;
    options?: RecorderOptions;
    ondataavailable: ((e: { data: Blob }) => void) | null = null;
    onstop: (() => void) | null = null;
    start = vi.fn(() => {
      this.state = "recording";
    });
    stop = vi.fn(() => {
      if (this.state === "inactive") {
        return;
      }
      this.state = "inactive";
      queueMicrotask(() => {
        this.ondataavailable?.({ data: new Blob(["voice"]) });
        this.onstop?.();
      });
    });
    constructor(_stream: MediaStream, options?: RecorderOptions) {
      this.options = options;
      this.mimeType = actualType ?? options?.mimeType ?? "";
      instances.push(this);
    }
  }
  return { Recorder: FakeMediaRecorder, instances };
}

describe("createBrowserRecorder", () => {
  it("records with the preferred type and types the clip with the actual mimeType", async () => {
    const { stream, track } = fakeStream();
    const { Recorder, instances } = fakeMediaRecorderClass(
      ["audio/webm;codecs=opus"],
      "audio/webm;codecs=opus",
    );
    const env: RecorderEnv = {
      getUserMedia: vi.fn(async () => stream),
      MediaRecorder: Recorder as unknown as typeof MediaRecorder,
    };
    const rec = await createBrowserRecorder(env);
    expect(env.getUserMedia).toHaveBeenCalledWith({ audio: true });
    expect(instances[0].options).toEqual({
      mimeType: "audio/webm;codecs=opus",
    });

    rec.start();
    expect(instances[0].start).toHaveBeenCalled();
    const clipPromise = rec.stop();
    rec.release();
    const clip = await clipPromise;
    expect(clip.type).toBe("audio/webm;codecs=opus");
    expect(clip.size).toBe(5);
    expect(track.stop).toHaveBeenCalledTimes(1);
    expect(instances[0].stop).toHaveBeenCalledTimes(1);
  });

  it("uses the browser default when no preferred type is supported", async () => {
    const { stream } = fakeStream();
    const { Recorder, instances } = fakeMediaRecorderClass(
      [],
      "audio/x-custom",
    );
    const rec = await createBrowserRecorder({
      getUserMedia: async () => stream,
      MediaRecorder: Recorder as unknown as typeof MediaRecorder,
    });
    expect(instances[0].options).toBeUndefined();
    expect(rec.mimeType).toBe("audio/x-custom");
  });

  it("release stops a running recorder and the mic, idempotently", async () => {
    const { stream, track } = fakeStream();
    const { Recorder, instances } = fakeMediaRecorderClass(["audio/webm"]);
    const rec = await createBrowserRecorder({
      getUserMedia: async () => stream,
      MediaRecorder: Recorder as unknown as typeof MediaRecorder,
    });
    rec.start();
    rec.release();
    rec.release();
    expect(instances[0].stop).toHaveBeenCalledTimes(1);
    expect(track.stop).toHaveBeenCalledTimes(1);
  });

  it("releases the mic when the recorder can't be built", async () => {
    const { stream, track } = fakeStream();
    class Broken {
      static isTypeSupported() {
        return true;
      }
      constructor() {
        throw new Error("NotSupportedError");
      }
    }
    await expect(
      createBrowserRecorder({
        getUserMedia: async () => stream,
        MediaRecorder: Broken as unknown as typeof MediaRecorder,
      }),
    ).rejects.toThrow();
    expect(track.stop).toHaveBeenCalledTimes(1);
  });

  it("rejects when the browser has no recording support", async () => {
    await expect(createBrowserRecorder({})).rejects.toThrow();
  });
});
