import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AnsweringMachine } from "./AnsweringMachine";
import * as api from "./lib/api";
import type { Message } from "./lib/api";
import { DEFAULT_VOICEMAIL_PROMPT } from "./lib/voicemailFlow";
import * as media from "./lib/voicemailMedia";

const HOME = 10001;

function message(over: Partial<Message> = {}): Message {
  return {
    id: "m1",
    homeNumber: HOME,
    fromHome: 10002,
    played: false,
    createdAt: "2026-10-31T21:41:00Z",
    ...over,
  };
}

// A minimal MediaRecorder for the greeting controls (jsdom has none).
class FakeMediaRecorder {
  ondataavailable: ((e: { data: Blob }) => void) | null = null;
  onstop: (() => void) | null = null;
  readonly mimeType = "audio/webm";

  start() {}

  stop() {
    this.ondataavailable?.({
      data: new Blob(["clip"], { type: "audio/webm" }),
    });
    this.onstop?.();
  }
}

function renderMachine(
  props: Partial<Parameters<typeof AnsweringMachine>[0]> = {},
) {
  return render(
    <AnsweringMachine homeNumber={HOME} playSound={vi.fn()} {...props} />,
  );
}

function lamp(): HTMLElement {
  return screen.getByRole("status", { name: /messages waiting/i });
}

function counter(): HTMLElement {
  return screen.getByRole("status", { name: /\d+ messages?, \d+ new/i });
}

describe("AnsweringMachine (PR-G5)", () => {
  beforeEach(() => {
    vi.stubGlobal("MediaRecorder", FakeMediaRecorder);
    vi.stubGlobal("navigator", {
      ...navigator,
      mediaDevices: {
        getUserMedia: vi
          .fn()
          .mockResolvedValue({ getTracks: () => [{ stop: vi.fn() }] }),
      },
    });
    URL.createObjectURL = vi.fn(() => "blob:greeting-preview");
    URL.revokeObjectURL = vi.fn();
    vi.spyOn(api, "fetchGreeting").mockResolvedValue(null);
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("is one labeled machine holding the messages and the greeting", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([]);
    renderMachine();

    const machine = screen.getByRole("region", { name: /answering machine/i });
    expect(
      within(machine).getByRole("region", { name: /messages/i }),
    ).toBeInTheDocument();
    expect(
      within(machine).getByRole("region", { name: /outgoing greeting/i }),
    ).toBeInTheDocument();
    expect(await screen.findByText(/no messages yet/i)).toBeInTheDocument();
  });

  // Table-driven: the lamp blinks (the --on class drives the CSS blink) while
  // any message is unplayed, and the counter shows the total with the new
  // count as text.
  it.each([
    {
      name: "unplayed messages light the lamp",
      list: [message({ id: "a" }), message({ id: "b", played: true })],
      wantOn: true,
      wantCount: "2 messages, 1 new",
      wantDigits: "02",
    },
    {
      name: "all played leaves the lamp dark",
      list: [message({ played: true })],
      wantOn: false,
      wantCount: "1 message, 0 new",
      wantDigits: "01",
    },
    {
      name: "an empty inbox reads zero",
      list: [],
      wantOn: false,
      wantCount: "0 messages, 0 new",
      wantDigits: "00",
    },
  ])("$name", async ({ list, wantOn, wantCount, wantDigits }) => {
    vi.spyOn(api, "listMessages").mockResolvedValue(list);
    renderMachine();

    await waitFor(() => expect(counter()).toHaveAccessibleName(wantCount));
    expect(counter()).toHaveTextContent(wantDigits);
    expect(lamp()).toHaveAttribute("data-waiting", String(wantOn));
    expect(lamp().classList.contains("answering-machine__light--on")).toBe(
      wantOn,
    );
  });

  it("shows who called and when for each message", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([
      message({ id: "a", fromHome: 10002 }),
      message({ id: "b", fromHome: null }),
    ]);
    renderMachine();

    const items = await screen.findAllByRole("listitem");
    expect(items[0]).toHaveTextContent("From 10002");
    expect(items[1]).toHaveTextContent("Unknown caller");
    const when = items[0].querySelector("time");
    expect(when).toHaveAttribute("datetime", "2026-10-31T21:41:00Z");
    expect(when?.textContent).not.toBe("");
  });

  it("plays a message: reels spin, it is marked played, and the reels stop when it ends", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([message()]);
    renderMachine();

    const cassette = screen.getByTestId("cassette");
    expect(cassette).toHaveAttribute("data-tape", "stopped");

    fireEvent.click(
      await screen.findByRole("button", { name: /play message from 10002/i }),
    );

    expect(cassette).toHaveAttribute("data-tape", "playing");
    const player = screen.getByLabelText(/message playback/i);
    expect(player).toHaveAttribute("src", api.playMessageUrl(HOME, "m1"));
    expect(screen.queryByText("New")).not.toBeInTheDocument();
    expect(counter()).toHaveAccessibleName("1 message, 0 new");

    // Pausing stops the reels; resuming starts them again.
    fireEvent.pause(player);
    expect(cassette).toHaveAttribute("data-tape", "stopped");
    fireEvent.play(player);
    expect(cassette).toHaveAttribute("data-tape", "playing");

    fireEvent.ended(player);
    expect(cassette).toHaveAttribute("data-tape", "stopped");
    expect(
      screen.queryByLabelText(/message playback/i),
    ).not.toBeInTheDocument();
  });

  it("deletes a message and the counter drops", async () => {
    vi.spyOn(api, "listMessages")
      .mockResolvedValueOnce([message()])
      .mockResolvedValueOnce([]);
    const del = vi.spyOn(api, "deleteMessage").mockResolvedValue();
    renderMachine();

    fireEvent.click(
      await screen.findByRole("button", { name: /delete message from 10002/i }),
    );

    await waitFor(() => expect(del).toHaveBeenCalledWith(HOME, "m1"));
    await waitFor(() =>
      expect(counter()).toHaveAccessibleName("0 messages, 0 new"),
    );
  });

  it("spins the reels while the greeting records", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([]);
    renderMachine();
    await screen.findByText(/no messages yet/i);

    fireEvent.click(screen.getByRole("button", { name: /record greeting/i }));
    const stop = await screen.findByRole("button", { name: /^stop$/i });
    expect(screen.getByTestId("cassette")).toHaveAttribute(
      "data-tape",
      "recording",
    );

    fireEvent.click(stop);
    expect(
      await screen.findByRole("button", { name: /save greeting/i }),
    ).toBeInTheDocument();
    expect(screen.getByTestId("cassette")).toHaveAttribute(
      "data-tape",
      "stopped",
    );
  });

  // PR-H1 bug: after a refresh the machine showed no greeting. On mount it
  // must load the stored greeting from the server and show it.
  it("shows the saved custom greeting after a page refresh", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([]);
    // Go through the real API helper: only the network is faked.
    vi.mocked(api.fetchGreeting).mockRestore();
    const fetchMock = vi.fn(async (input: Parameters<typeof fetch>[0]) => {
      if (String(input) === `/api/homes/${HOME}/greeting`) {
        return new Response("clip", {
          status: 200,
          headers: {
            "Content-Type": "audio/webm",
            "Last-Modified": "Sat, 31 Oct 2026 21:41:00 GMT",
          },
        });
      }
      return new Response(null, { status: 404 });
    });
    vi.stubGlobal("fetch", fetchMock);
    renderMachine();

    const section = screen.getByRole("region", { name: /outgoing greeting/i });
    expect(
      await within(section).findByText("Custom greeting"),
    ).toBeInTheDocument();
    expect(
      within(section).getByRole("button", { name: /play greeting/i }),
    ).toBeInTheDocument();
  });

  it("spins the reels while the greeting plays", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([]);
    let finish: () => void = () => undefined;
    const done = new Promise<void>((resolve) => (finish = resolve));
    const speak = vi
      .spyOn(media, "speakBrowserPrompt")
      .mockReturnValue({ done, stop: () => finish() });
    renderMachine();

    fireEvent.click(
      await screen.findByRole("button", { name: /play greeting/i }),
    );
    expect(speak).toHaveBeenCalledWith(DEFAULT_VOICEMAIL_PROMPT);
    expect(screen.getByTestId("cassette")).toHaveAttribute(
      "data-tape",
      "playing",
    );

    await act(async () => finish());
    expect(screen.getByTestId("cassette")).toHaveAttribute(
      "data-tape",
      "stopped",
    );
  });

  it("re-fetches the inbox when the reload token changes", async () => {
    const list = vi
      .spyOn(api, "listMessages")
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([message()]);
    const view = renderMachine({ reloadToken: 0 });
    await screen.findByText(/no messages yet/i);
    expect(list).toHaveBeenCalledTimes(1);

    view.rerender(
      <AnsweringMachine
        homeNumber={HOME}
        playSound={vi.fn()}
        reloadToken={1}
      />,
    );

    expect(await screen.findByText("From 10002")).toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(2);
  });
});
