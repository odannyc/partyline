import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { GreetingRecorder } from "./GreetingRecorder";
import { ApiError } from "./lib/api";
import * as api from "./lib/api";
import type { Greeting, StoredGreeting } from "./lib/api";
import {
  DEFAULT_VOICEMAIL_PROMPT,
  type PlaybackHandle,
} from "./lib/voicemailFlow";

const HOME = 10001;

// FakeMediaRecorder is a minimal stand-in for the browser MediaRecorder that
// jsdom does not provide. start() captures, and stop() emits a single chunk
// then fires onstop, mirroring the real event flow the component relies on.
class FakeMediaRecorder {
  static lastMime = "audio/webm";
  ondataavailable: ((e: { data: Blob }) => void) | null = null;
  onstop: (() => void) | null = null;
  readonly mimeType: string;
  state: "inactive" | "recording" = "inactive";

  constructor(stream: MediaStream) {
    void stream;
    this.mimeType = FakeMediaRecorder.lastMime;
  }

  start() {
    this.state = "recording";
  }

  stop() {
    this.state = "inactive";
    this.ondataavailable?.({
      data: new Blob(["clip-bytes"], { type: this.mimeType }),
    });
    this.onstop?.();
  }
}

function fakeStream(): MediaStream {
  // Only getTracks()[].stop() is exercised by the component.
  return {
    getTracks: () => [{ stop: vi.fn() }],
  } as unknown as MediaStream;
}

function stored(over: Partial<StoredGreeting> = {}): StoredGreeting {
  return {
    audio: new Blob(["saved-clip"], { type: "audio/webm" }),
    recordedAt: "2026-10-31T21:41:00.000Z",
    ...over,
  };
}

/** A playback handle the test finishes or fails by hand. */
function controllablePlayback() {
  let finish: () => void = () => undefined;
  let fail: () => void = () => undefined;
  const done = new Promise<void>((resolve, reject) => {
    finish = resolve;
    fail = () => reject(new Error("playback failed"));
  });
  const handle: PlaybackHandle = { done, stop: vi.fn(() => finish()) };
  return { handle, finish: () => finish(), fail: () => fail() };
}

function greeting(over: Partial<Greeting> = {}): Greeting {
  return {
    id: "g1",
    homeNumber: HOME,
    contentType: "audio/webm",
    createdAt: "2026-10-31T00:00:00Z",
    ...over,
  };
}

describe("GreetingRecorder", () => {
  beforeEach(() => {
    FakeMediaRecorder.lastMime = "audio/webm";
    vi.stubGlobal("MediaRecorder", FakeMediaRecorder);
    vi.stubGlobal("navigator", {
      ...navigator,
      mediaDevices: { getUserMedia: vi.fn().mockResolvedValue(fakeStream()) },
    });
    // jsdom has no object-URL support; stub so preview/cleanup work.
    URL.createObjectURL = vi.fn(() => "blob:greeting-preview");
    URL.revokeObjectURL = vi.fn();
    // The home starts on the default greeting unless a test says otherwise.
    vi.spyOn(api, "fetchGreeting").mockResolvedValue(null);
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  // A full record -> preview -> save pass: the preview control appears before
  // any save (Req 13.1) and the accepted take is uploaded for the home (Req
  // 13.2/13.3 — the backend replaces the single greeting).
  it("records, previews, then saves the take", async () => {
    const save = vi.spyOn(api, "saveGreeting").mockResolvedValue(greeting());
    const onSaved = vi.fn();
    render(<GreetingRecorder homeNumber={HOME} onSaved={onSaved} />);

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));
    // Preview must be reachable before the clip can be saved.
    fireEvent.click(await screen.findByRole("button", { name: /^stop$/i }));
    expect(
      await screen.findByRole("button", { name: /save greeting/i }),
    ).toBeInTheDocument();
    expect(screen.getByLabelText(/greeting preview/i)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /save greeting/i }));

    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
    const [sentHome, sentClip] = save.mock.calls[0];
    expect(sentHome).toBe(HOME);
    expect((sentClip as Blob).type).toBe("audio/webm");
    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(greeting()));
    // After a successful save the recorder returns to idle (ready to re-record).
    expect(
      await screen.findByRole("button", { name: /record greeting/i }),
    ).toBeInTheDocument();
  });

  // PR-H1: after a save the section re-loads and shows the stored greeting.
  it("shows the new custom greeting after saving", async () => {
    vi.spyOn(api, "saveGreeting").mockResolvedValue(greeting());
    vi.mocked(api.fetchGreeting)
      .mockResolvedValueOnce(null)
      .mockResolvedValueOnce(stored());
    render(<GreetingRecorder homeNumber={HOME} />);
    expect(await screen.findByText("Default greeting")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));
    fireEvent.click(await screen.findByRole("button", { name: /^stop$/i }));
    fireEvent.click(
      await screen.findByRole("button", { name: /save greeting/i }),
    );

    expect(await screen.findByText("Custom greeting")).toBeInTheDocument();
    expect(api.fetchGreeting).toHaveBeenCalledTimes(2);
  });

  // Re-recording from preview discards the first take and never uploads it.
  it("discards the take when re-recording", async () => {
    const save = vi.spyOn(api, "saveGreeting");
    render(<GreetingRecorder homeNumber={HOME} />);

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));
    fireEvent.click(await screen.findByRole("button", { name: /^stop$/i }));
    fireEvent.click(await screen.findByRole("button", { name: /re-record/i }));

    expect(
      await screen.findByRole("button", { name: /record greeting/i }),
    ).toBeInTheDocument();
    expect(save).not.toHaveBeenCalled();
  });

  // Table-driven (it.each) — the idiomatic Vitest approach; no property-based
  // frameworks. Each backend rejection the save can hit (invalid type/size ->
  // 400, too large, or an unexpected failure) surfaces inline and leaves the
  // take previewable so the member can retry (Req 13.4).
  it.each([
    {
      name: "invalid type/size rejection (400)",
      err: new ApiError(
        400,
        "greeting must be an audio clip within the size limit",
      ),
      reason: /audio clip within the size limit/i,
    },
    {
      name: "too-large rejection (400)",
      err: new ApiError(400, "greeting is too large"),
      reason: /too large/i,
    },
    {
      name: "unexpected failure",
      err: new Error("network down"),
      reason: /could not save greeting/i,
    },
  ])("surfaces a $name as an inline error", async ({ err, reason }) => {
    vi.spyOn(api, "saveGreeting").mockRejectedValue(err);
    render(<GreetingRecorder homeNumber={HOME} />);

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));
    fireEvent.click(await screen.findByRole("button", { name: /^stop$/i }));
    fireEvent.click(
      await screen.findByRole("button", { name: /save greeting/i }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(reason);
    // The take is kept so the member can retry the save.
    expect(
      screen.getByRole("button", { name: /save greeting/i }),
    ).toBeInTheDocument();
  });

  // Table-driven: the MediaRecorder MIME type the browser picked flows through
  // to the uploaded clip, so the backend receives the real recorded type.
  it.each([
    { mime: "audio/webm" },
    { mime: "audio/ogg" },
    { mime: "audio/mp4" },
  ])("uploads the recorded clip with its $mime type", async ({ mime }) => {
    FakeMediaRecorder.lastMime = mime;
    const save = vi
      .spyOn(api, "saveGreeting")
      .mockResolvedValue(greeting({ contentType: mime }));
    render(<GreetingRecorder homeNumber={HOME} />);

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));
    fireEvent.click(await screen.findByRole("button", { name: /^stop$/i }));
    fireEvent.click(
      await screen.findByRole("button", { name: /save greeting/i }),
    );

    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
    const sentClip = save.mock.calls[0][1] as Blob;
    expect(sentClip.type).toBe(mime);
  });

  // A microphone denial is surfaced rather than crashing, and no take is left.
  it("surfaces a microphone access failure", async () => {
    (
      navigator.mediaDevices.getUserMedia as ReturnType<typeof vi.fn>
    ).mockRejectedValueOnce(new Error("denied"));
    render(<GreetingRecorder homeNumber={HOME} />);

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /could not access the microphone/i,
    );
    expect(
      screen.getByRole("button", { name: /record greeting/i }),
    ).toBeInTheDocument();
  });
});

// PR-H1: the section always shows the home's current greeting and lets the
// member play it the way a caller hears it, or switch back to the default.
describe("GreetingRecorder current greeting", () => {
  beforeEach(() => {
    vi.stubGlobal("MediaRecorder", FakeMediaRecorder);
    vi.stubGlobal("navigator", {
      ...navigator,
      mediaDevices: { getUserMedia: vi.fn().mockResolvedValue(fakeStream()) },
    });
    URL.createObjectURL = vi.fn(() => "blob:greeting-preview");
    URL.revokeObjectURL = vi.fn();
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("shows the default greeting with its prompt and speaks it on Play", async () => {
    vi.spyOn(api, "fetchGreeting").mockResolvedValue(null);
    const spoken = controllablePlayback();
    const speak = vi.fn(() => spoken.handle);
    const playClip = vi.fn();
    const onPlayingChange = vi.fn();
    render(
      <GreetingRecorder
        homeNumber={HOME}
        speak={speak}
        playClip={playClip}
        onPlayingChange={onPlayingChange}
      />,
    );

    expect(await screen.findByText("Default greeting")).toBeInTheDocument();
    expect(
      screen.getByText(DEFAULT_VOICEMAIL_PROMPT, { exact: false }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /use default/i }),
    ).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /play greeting/i }));
    expect(speak).toHaveBeenCalledWith(DEFAULT_VOICEMAIL_PROMPT);
    expect(playClip).not.toHaveBeenCalled();
    expect(onPlayingChange).toHaveBeenLastCalledWith(true);

    await act(async () => spoken.finish());
    expect(onPlayingChange).toHaveBeenLastCalledWith(false);
    expect(
      screen.getByRole("button", { name: /play greeting/i }),
    ).toBeInTheDocument();
  });

  it("shows a custom greeting with its recorded time and plays the clip", async () => {
    const saved = stored();
    vi.spyOn(api, "fetchGreeting").mockResolvedValue(saved);
    const clip = controllablePlayback();
    const playClip = vi.fn(() => clip.handle);
    const speak = vi.fn();
    render(
      <GreetingRecorder homeNumber={HOME} playClip={playClip} speak={speak} />,
    );

    expect(await screen.findByText("Custom greeting")).toBeInTheDocument();
    expect(document.querySelector("time")).toHaveAttribute(
      "datetime",
      saved.recordedAt,
    );

    fireEvent.click(screen.getByRole("button", { name: /play greeting/i }));
    expect(playClip).toHaveBeenCalledWith(saved.audio);
    expect(speak).not.toHaveBeenCalled();

    // Stop halts playback and brings Play back.
    fireEvent.click(screen.getByRole("button", { name: /stop greeting/i }));
    expect(clip.handle.stop).toHaveBeenCalled();
    expect(
      screen.getByRole("button", { name: /play greeting/i }),
    ).toBeInTheDocument();
  });

  it("surfaces a playback failure", async () => {
    vi.spyOn(api, "fetchGreeting").mockResolvedValue(stored());
    const clip = controllablePlayback();
    render(<GreetingRecorder homeNumber={HOME} playClip={() => clip.handle} />);
    fireEvent.click(
      await screen.findByRole("button", { name: /play greeting/i }),
    );

    await act(async () => clip.fail());
    expect(screen.getByRole("alert")).toHaveTextContent(
      /could not play the greeting/i,
    );
  });

  it("switches a custom greeting back to the default", async () => {
    vi.spyOn(api, "fetchGreeting")
      .mockResolvedValueOnce(stored())
      .mockResolvedValueOnce(null);
    const del = vi.spyOn(api, "deleteGreeting").mockResolvedValue();
    render(<GreetingRecorder homeNumber={HOME} />);

    fireEvent.click(
      await screen.findByRole("button", { name: /use default/i }),
    );

    await waitFor(() => expect(del).toHaveBeenCalledWith(HOME));
    expect(await screen.findByText("Default greeting")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /use default/i }),
    ).not.toBeInTheDocument();
  });

  it("stops playback when recording starts", async () => {
    vi.spyOn(api, "fetchGreeting").mockResolvedValue(stored());
    const clip = controllablePlayback();
    render(<GreetingRecorder homeNumber={HOME} playClip={() => clip.handle} />);
    fireEvent.click(
      await screen.findByRole("button", { name: /play greeting/i }),
    );

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));

    expect(clip.handle.stop).toHaveBeenCalled();
    expect(
      await screen.findByRole("button", { name: /^stop$/i }),
    ).toBeInTheDocument();
  });
});
