import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MemberView } from "./lib/wsMessages";
import type { PresenceSignalHandlers, PresenceState } from "./usePresence";
import type { Member } from "./lib/api";
import * as api from "./lib/api";
import { BEEP_MS, NOTICE_MS } from "./lib/voicemailFlow";
import { machineAnswered, voicemailFakes } from "./lib/voicemailTestKit";

// Drive the two presence panels from a controllable usePresence return so this
// test asserts HomeScreen renders Who's_On_The_Line distinct from Who's_Home
// and reflects the live ON_THE_LINE roster (task 6.2 / Req 10.6) without a real
// socket. The outbound intents are no-ops here.
const presenceReturn: { value: PresenceState } = {
  value: {
    whosHome: [],
    callState: "Idle",
    onTheLine: [],
    dial: vi.fn(),
    pickup: vi.fn(),
    hangup: vi.fn(),
    audioBlocked: false,
    enableAudio: vi.fn(),
    audioError: null,
  },
};

// The latest signal handlers HomeScreen passed to usePresence, so a test can
// fire an inbound signal (e.g. MACHINE_ANSWERED) the way the socket would.
const presenceSignals: { value: PresenceSignalHandlers } = { value: {} };

vi.mock("./usePresence", () => ({
  usePresence: (
    _home: number,
    _member: string,
    signals: PresenceSignalHandlers = {},
  ) => {
    presenceSignals.value = signals;
    return presenceReturn.value;
  },
}));

// Import after the mock is registered.
import { HomeScreen } from "./HomeScreen";

const MEMBER: Member = { id: "m-1", homeNumber: 10001, name: "Alice" };

// The answering machine on the home screen loads the inbox on mount; keep it
// empty unless a test says otherwise. Re-spied before every test because each
// describe restores all mocks afterwards.
beforeEach(() => {
  vi.spyOn(api, "listMessages").mockResolvedValue([]);
  vi.spyOn(api, "fetchGreeting").mockResolvedValue(null);
});

function setPresence(over: Partial<PresenceState>): void {
  presenceReturn.value = { ...presenceReturn.value, ...over };
}

async function renderHome(): Promise<void> {
  // Keep the phonebook quiet so the panels under test are the only rosters.
  vi.spyOn(api, "listContacts").mockResolvedValue([]);
  render(
    <HomeScreen
      member={MEMBER}
      onLeaveHome={vi.fn()}
      playTransition={vi.fn()}
    />,
  );
  // Let the sibling Phonebook finish its async load so its state update is
  // flushed inside act() — it has no bearing on the panels under test.
  await screen.findByText(/no saved contacts yet/i);
}

/** The Who's_On_The_Line panel, located by its distinct heading so the test
 * never confuses it with the Who's_Home panel. */
function onTheLinePanel(): HTMLElement {
  const heading = screen.getByRole("heading", { name: /who.s on the line/i });
  // The panel is the <section> wrapping the heading.
  const section = heading.closest("section");
  if (!section) {
    throw new Error("Who's On The Line panel section not found");
  }
  return section;
}

function whosHomePanel(): HTMLElement {
  const heading = screen.getByRole("heading", { name: /who.s home/i });
  const section = heading.closest("section");
  if (!section) {
    throw new Error("Who's Home panel section not found");
  }
  return section;
}

describe("HomeScreen presence panels", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  it("renders Who's_On_The_Line and Who's_Home as two distinct panels", async () => {
    setPresence({ whosHome: [], onTheLine: [] });
    await renderHome();

    const home = whosHomePanel();
    const line = onTheLinePanel();
    expect(home).not.toBe(line);
    expect(home).toHaveClass("whos-home-panel");
    expect(line).toHaveClass("on-the-line-panel");
  });

  it("shows the on-the-line empty state when no call is up", async () => {
    setPresence({ onTheLine: [] });
    await renderHome();

    expect(
      within(onTheLinePanel()).getByText("Line\u2019s quiet."),
    ).toBeInTheDocument();
  });

  it("lists the live ON_THE_LINE participants under the distinct panel", async () => {
    const onTheLine: MemberView[] = [
      { id: "m-1", name: "Alice" },
      { id: "m-2", name: "Bob" },
    ];
    setPresence({ onTheLine });
    await renderHome();

    const items = within(onTheLinePanel()).getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual(["Alice", "Bob"]);
  });

  it("keeps the two rosters independent (on-the-line is a subset of home)", async () => {
    // Three people are home; only Bob is on the call. Who's_On_The_Line must
    // show only Bob, distinct from the fuller Who's_Home roster (Req 10.6).
    setPresence({
      whosHome: [
        { id: "m-1", name: "Alice" },
        { id: "m-2", name: "Bob" },
        { id: "m-3", name: "Carol" },
      ],
      onTheLine: [{ id: "m-2", name: "Bob" }],
    });
    await renderHome();

    const homeNames = within(whosHomePanel())
      .getAllByRole("listitem")
      .map((li) => li.textContent);
    const lineNames = within(onTheLinePanel())
      .getAllByRole("listitem")
      .map((li) => li.textContent);

    // Alice is the signed-in member, so her chip reads "(you)" (PR-H2).
    expect(homeNames).toEqual(["Alice (you)", "Bob", "Carol"]);
    expect(lineNames).toEqual(["Bob"]);
  });

  it("puts both groups in the presence strip between the status area and the phone (PR-H2)", async () => {
    await renderHome();

    const strip = screen.getByTestId("presence-strip");
    expect(strip).toContainElement(whosHomePanel());
    expect(strip).toContainElement(onTheLinePanel());

    // Document order: status area, then the strip, then the phone.
    const status = screen.getByTestId("home-status");
    const phone = screen.getByRole("region", { name: /retro handset/i });
    expect(
      status.compareDocumentPosition(strip) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(
      strip.compareDocumentPosition(phone) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();

    // The strip sits above the device tabs, not inside any device (PR-H5).
    const devices = screen.getByTestId("home-devices");
    expect(devices).not.toContainElement(whosHomePanel());
    expect(devices).not.toContainElement(onTheLinePanel());
    expect(
      strip.compareDocumentPosition(devices) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });
});

describe("HomeScreen sound playback", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  // Table-driven over the call states that trigger an audible cue: entering
  // Busy / Active fires the matching sound cue through the injected player, so
  // the audio stays wired even though the visible caption strip is gone.
  it.each([
    { to: "Busy" as const, event: "BUSY" },
    { to: "Active" as const, event: "CONNECT" },
  ])("plays the $event cue when the line enters $to", async ({ to, event }) => {
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    const playSound = vi.fn(() => ({ stop: vi.fn() }));
    const { rerender } = render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={playSound}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);

    setPresence({ callState: to });
    rerender(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={playSound}
      />,
    );

    expect(playSound).toHaveBeenCalledWith(event);
  });

  it("plays the pickup and hang-up transitions when the handset is used", async () => {
    setPresence({ callState: "Active" });
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    const playTransition = vi.fn();
    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={playTransition}
        playSound={vi.fn(() => ({ stop: vi.fn() }))}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);

    // Start on-hook: lift to answer (PICKUP), which flips the hook button to
    // "Hang up"; then hang up to fire the HANGUP transition.
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    expect(playTransition).toHaveBeenCalledWith("PICKUP");
    fireEvent.click(screen.getByRole("button", { name: /hang up/i }));
    expect(playTransition).toHaveBeenCalledWith("HANGUP");
  });

  // PR-G3: a number keyed in on-hook is placed by lifting the receiver, as if
  // Call were pressed: the DIAL goes out and no dial tone or lift clunk plays.
  it("lifting with a complete number dials it with no dial tone", async () => {
    const dial = vi.fn();
    setPresence({ callState: "Idle", dial });
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    const playSound = vi.fn(() => ({ stop: vi.fn() }));
    const playDialTone = vi.fn(() => ({ stop: vi.fn() }));
    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={playSound}
        playDialTone={playDialTone}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);

    for (const key of ["1", "0", "0", "0", "2"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${key}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));

    expect(dial).toHaveBeenCalledWith(10002);
    expect(playDialTone).not.toHaveBeenCalled();
    expect(playSound).not.toHaveBeenCalledWith("OFF_HOOK");
    // The receiver is off the cradle now.
    expect(
      screen.getByRole("button", { name: /hang up/i }),
    ).toBeInTheDocument();
  });
});

describe("HomeScreen mic pre-warm (PR-B3)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  // Entering the home primes microphone permission once: the injected warm-up
  // helper is invoked on mount so the mic is granted/warm before any call
  // connects (PR-B3).
  it("invokes the mic warm-up once on mount", async () => {
    const warmUpMic = vi.fn().mockResolvedValue(undefined);
    vi.spyOn(api, "listContacts").mockResolvedValue([]);

    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        warmUpMic={warmUpMic}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);

    expect(warmUpMic).toHaveBeenCalledTimes(1);
  });

  // A denied / unavailable mic is non-fatal: a rejecting warm-up must not break
  // render or signaling. The home screen still mounts and shows its content.
  it("renders normally when the mic warm-up rejects (denial is non-fatal)", async () => {
    const warmUpMic = vi.fn().mockRejectedValue(new Error("permission denied"));
    vi.spyOn(api, "listContacts").mockResolvedValue([]);

    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        warmUpMic={warmUpMic}
      />,
    );
    // The screen renders despite the rejection; signaling UI is present.
    await screen.findByText(/no saved contacts yet/i);
    expect(warmUpMic).toHaveBeenCalledTimes(1);
    expect(screen.getByText(/signed in as alice/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /lift handset/i })).toBeTruthy();
  });
});

describe("HomeScreen Leave Home", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  // Table-driven over the logout outcome: whether the network call resolves or
  // rejects, clicking "Leave Home" always calls logout() (revoking only this
  // browser's session) and then hands back to the app to clear the local
  // identity (Req 18.6, 18.7).
  it.each([
    { name: "logout resolves", logoutImpl: () => Promise.resolve() },
    {
      name: "logout rejects (still leaves locally)",
      logoutImpl: () => Promise.reject(new Error("network down")),
    },
  ])(
    "calls logout and clears local identity when $name",
    async ({ logoutImpl }) => {
      const logoutSpy = vi.spyOn(api, "logout").mockImplementation(logoutImpl);
      const onLeaveHome = vi.fn();
      vi.spyOn(api, "listContacts").mockResolvedValue([]);

      render(
        <HomeScreen
          member={MEMBER}
          onLeaveHome={onLeaveHome}
          playTransition={vi.fn()}
        />,
      );
      await screen.findByText(/no saved contacts yet/i);

      fireEvent.click(screen.getByRole("button", { name: /leave home/i }));

      await waitFor(() => expect(onLeaveHome).toHaveBeenCalledTimes(1));
      expect(logoutSpy).toHaveBeenCalledTimes(1);
    },
  );
});

// --- Shared-line lockout (PR-D1) -------------------------------------------

describe("HomeScreen shared-line lockout (PR-D1)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  it("hides the 'someone at home is on the line' note while Idle", async () => {
    setPresence({ callState: "Idle" });
    await renderHome();
    expect(screen.queryByTestId("shared-line-note")).toBeNull();
  });

  it.each(["Dialing", "Ringing", "Active", "Busy"] as const)(
    "shows the shared-line note when the line is %s",
    async (state) => {
      setPresence({ callState: state });
      await renderHome();
      const note = screen.getByTestId("shared-line-note");
      expect(note).toHaveTextContent(/someone at home is on the line/i);
    },
  );

  it.each(["Dialing", "Ringing", "Active", "Busy"] as const)(
    "disables the dial pad + Call button when the line is %s",
    async (state) => {
      setPresence({ callState: state });
      await renderHome();
      // The dial-pad digit keys and the Call button are both disabled: the
      // shared line is in use, so a housemate cannot dial over it.
      expect(screen.getByRole("button", { name: "Dial 1" })).toBeDisabled();
      expect(screen.getByRole("button", { name: /^call$/i })).toBeDisabled();
    },
  );

  it("keeps the dial pad + Call button enabled while Idle", async () => {
    setPresence({ callState: "Idle" });
    await renderHome();
    expect(screen.getByRole("button", { name: "Dial 1" })).toBeEnabled();
    expect(screen.getByRole("button", { name: /^call$/i })).toBeEnabled();
  });

  it.each(["Ringing", "Active"] as const)(
    "keeps pickup/answer (handset lift) available when the line is %s",
    async (state) => {
      setPresence({ callState: state });
      const pickup = vi.fn();
      setPresence({ callState: state, pickup });
      vi.spyOn(api, "listContacts").mockResolvedValue([]);
      render(
        <HomeScreen
          member={MEMBER}
          onLeaveHome={vi.fn()}
          playTransition={vi.fn()}
          playSound={vi.fn(() => ({ stop: vi.fn() }))}
        />,
      );
      await screen.findByText(/no saved contacts yet/i);
      // The lift control is present and answering the ringing/active call still
      // works even though the outbound dial pad is locked out.
      const lift = screen.getByRole("button", { name: /lift handset/i });
      expect(lift).toBeEnabled();
      fireEvent.click(lift);
      expect(pickup).toHaveBeenCalledTimes(1);
    },
  );
});

// --- Dialing indicator removal (PR-D2 / D-PR-D2) ---------------------------
//
// The persistent "Dialing XXXXX…" paragraph was removed: it lingered even after
// the call connected and went Active, reading confusingly as "still dialing"
// during an active call. The "Line: {callState}" readout is now the single
// source of call progress. The `dialing` target is still tracked internally so
// the Busy signal can name which number is busy — that path must keep working.
describe("HomeScreen dialing indicator removal (PR-D2)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  // Dial 10002 via the handset: lift, type the five digits, press Call. Returns
  // the render result's rerender so the test can advance the line through live
  // call states while the staged `dialing` target is set.
  async function dialNumber() {
    setPresence({ callState: "Idle", dial: vi.fn() });
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    const ui = (
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={vi.fn(() => ({ stop: vi.fn() }))}
      />
    );
    const { rerender } = render(ui);
    await screen.findByText(/no saved contacts yet/i);

    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    for (const key of ["1", "0", "0", "0", "2"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${key}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
    return rerender;
  }

  it.each(["Dialing", "Active"] as const)(
    "never renders a 'Dialing XXXXX' indicator while the line is %s",
    async (state) => {
      const rerender = await dialNumber();
      setPresence({ callState: state });
      rerender(
        <HomeScreen
          member={MEMBER}
          onLeaveHome={vi.fn()}
          playTransition={vi.fn()}
          playSound={vi.fn(() => ({ stop: vi.fn() }))}
        />,
      );
      // No persistent dialing-target line — the only call-progress signal is
      // the "Line: {callState}" readout.
      expect(screen.queryByText(/dialing 10002/i)).not.toBeInTheDocument();
      expect(document.querySelector(".dialing-status")).toBeNull();
      expect(
        screen.getByText(new RegExp(`Line: ${state}`, "i")),
      ).toBeInTheDocument();
    },
  );

  it("still names the dialed number in the Busy signal (dialing state retained)", async () => {
    const rerender = await dialNumber();
    setPresence({ callState: "Busy" });
    rerender(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={vi.fn(() => ({ stop: vi.fn() }))}
      />,
    );
    // The Busy signal still depends on `dialing` to tell the member WHICH number
    // is busy, so that path must keep working after the indicator was removed.
    const busy = screen.getByTestId("busy-signal");
    expect(busy).toHaveTextContent(/10002 is busy — the line is in use/i);
    // And still no persistent "Dialing" indicator.
    expect(screen.queryByText(/dialing 10002/i)).not.toBeInTheDocument();
  });
});

describe("HomeScreen blocked call audio prompt (PR-E2)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ audioBlocked: false, enableAudio: vi.fn() });
  });

  it("hides the enable-audio button while playback is allowed", async () => {
    setPresence({ audioBlocked: false });
    await renderHome();

    expect(
      screen.queryByRole("button", { name: /click to enable call audio/i }),
    ).not.toBeInTheDocument();
  });

  it("shows the enable-audio button when blocked and calls enableAudio on click", async () => {
    const enableAudio = vi.fn();
    setPresence({ audioBlocked: true, enableAudio });
    await renderHome();

    fireEvent.click(
      screen.getByRole("button", { name: /click to enable call audio/i }),
    );

    expect(enableAudio).toHaveBeenCalledTimes(1);
  });
});

describe("HomeScreen microphone availability warning (PR-E3)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  async function renderWithMic(
    micStatus: "ok" | "insecure-origin" | "unsupported",
  ): Promise<void> {
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        micStatus={micStatus}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
  }

  it("shows no warning when the mic is available", async () => {
    await renderWithMic("ok");
    expect(screen.queryByTestId("mic-warning")).not.toBeInTheDocument();
  });

  it("warns on an insecure origin, naming the origin and the workaround", async () => {
    await renderWithMic("insecure-origin");
    const warning = screen.getByTestId("mic-warning");
    expect(warning).toHaveAttribute("role", "alert");
    expect(warning).toHaveTextContent(/microphone is unavailable/i);
    expect(warning).toHaveTextContent(window.location.origin);
    expect(warning).toHaveTextContent(/HTTPS or localhost/i);
    expect(warning).toHaveTextContent(/calling between two computers/i);
    expect(warning).toHaveTextContent("docs/development.md");
  });

  it("shows a shorter warning when the browser has no mic support", async () => {
    await renderWithMic("unsupported");
    const warning = screen.getByTestId("mic-warning");
    expect(warning).toHaveAttribute("role", "alert");
    expect(warning).toHaveTextContent(/doesn.t support microphone access/i);
    expect(warning).not.toHaveTextContent(/calling between two computers/i);
  });
});

describe("HomeScreen call audio error notice (PR-E4)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ audioError: null });
  });

  it("shows no notice when call audio is fine", async () => {
    setPresence({ audioError: null });
    await renderHome();
    expect(screen.queryByTestId("audio-error")).not.toBeInTheDocument();
  });

  it.each([
    { kind: "connect", text: /couldn.t connect call audio/i },
    { kind: "microphone", text: /couldn.t use your microphone.*still hear/i },
  ] as const)("shows the $kind notice as an alert", async ({ kind, text }) => {
    setPresence({ audioError: kind });
    await renderHome();
    const notice = screen.getByTestId("audio-error");
    expect(notice).toHaveAttribute("role", "alert");
    expect(notice).toHaveTextContent(text);
  });
});

describe("HomeScreen voicemail (PR-F6)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  /** Render a caller whose line is Dialing, with the receiver lifted, and
   * fake voicemail seams. The beep is left to HomeScreen's own sound player
   * so the test sees the MACHINE_BEEP cue. */
  async function renderCaller() {
    const fakes = voicemailFakes({ speak: vi.fn(() => null) });
    const { playBeep: _beep, ...seams } = fakes.deps;
    void _beep;
    const hangup = vi.fn();
    setPresence({ callState: "Dialing", hangup });
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    const playSound = vi.fn(() => ({ stop: vi.fn() }));
    const view = render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={playSound}
        playDialTone={() => ({ stop: vi.fn() })}
        micStatus="ok"
        voicemail={seams}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    return { ...fakes, hangup, playSound, view };
  }

  async function machineAnswers(clock: {
    advance: (ms: number) => Promise<void>;
  }) {
    act(() => {
      presenceSignals.value.onMachineAnswered?.(
        machineAnswered({ hasGreeting: false }),
      );
    });
    await act(async () => {
      await clock.advance(BEEP_MS);
    });
  }

  it("shows the leaving-a-message panel with a countdown on MACHINE_ANSWERED", async () => {
    const t = await renderCaller();
    expect(screen.queryByTestId("voicemail-panel")).not.toBeInTheDocument();

    await machineAnswers(t.clock);
    const panel = screen.getByTestId("voicemail-panel");
    expect(panel).toHaveTextContent(/leaving a message for 10002/i);
    expect(t.playSound).toHaveBeenCalledWith("MACHINE_BEEP");
    expect(t.recorder.start).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("timer")).toHaveTextContent("2:00 left");

    await act(async () => {
      await t.clock.advance(3_000);
    });
    expect(screen.getByRole("timer")).toHaveTextContent("1:57 left");
  });

  it("hang-up ends the voicemail: uploads once, sends HANGUP, shows the notice", async () => {
    const t = await renderCaller();
    await machineAnswers(t.clock);
    await act(async () => {
      await t.clock.advance(4_000);
    });

    fireEvent.click(screen.getByRole("button", { name: /hang up/i }));
    expect(t.hangup).toHaveBeenCalledTimes(1);
    await act(async () => {
      await t.clock.flush();
    });
    expect(t.recorder.release).toHaveBeenCalled();
    expect(t.deps.upload).toHaveBeenCalledTimes(1);
    expect(vi.mocked(t.deps.upload).mock.calls[0][2]).toBeCloseTo(4);
    expect(screen.getByTestId("voicemail-panel")).toHaveTextContent(
      "Message sent",
    );

    await act(async () => {
      await t.clock.advance(NOTICE_MS);
    });
    expect(screen.queryByTestId("voicemail-panel")).not.toBeInTheDocument();
  });

  it("shows the failure notice when the upload fails", async () => {
    const t = await renderCaller();
    vi.mocked(t.deps.upload).mockRejectedValue(new api.ApiError(410, "gone"));
    await machineAnswers(t.clock);
    fireEvent.click(screen.getByRole("button", { name: /hang up/i }));
    await act(async () => {
      await t.clock.flush();
    });
    expect(screen.getByRole("alert")).toHaveTextContent(
      /couldn.t send your message/i,
    );
  });

  it("releases the mic without uploading when the screen unmounts mid-recording", async () => {
    const t = await renderCaller();
    await machineAnswers(t.clock);
    t.view.unmount();
    expect(t.recorder.release).toHaveBeenCalled();
    await t.clock.advance(200_000);
    expect(t.deps.upload).not.toHaveBeenCalled();
  });

  it("shows the mic notice and records nothing when the mic is unavailable", async () => {
    const fakes = voicemailFakes();
    // Leave the mic check to HomeScreen, which uses its own mic status.
    const { micStatus: _mic, ...seams } = fakes.deps;
    void _mic;
    setPresence({ callState: "Dialing" });
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={vi.fn(() => ({ stop: vi.fn() }))}
        micStatus="insecure-origin"
        voicemail={seams}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
    act(() => {
      presenceSignals.value.onMachineAnswered?.(machineAnswered());
    });
    expect(screen.getByTestId("voicemail-panel")).toHaveTextContent(
      /microphone is unavailable, so you can.t leave a message/i,
    );
    await act(async () => {
      await fakes.clock.advance(200_000);
    });
    expect(fakes.deps.createRecorder).not.toHaveBeenCalled();
    expect(fakes.deps.upload).not.toHaveBeenCalled();
  });
});

describe("HomeScreen ringback (PR-G4)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  /** Render an idle home with an injected ringback whose stop is a spy (and
   * logs to `log`), plus voicemail fakes so MACHINE_ANSWERED runs offline. */
  async function renderHomeWithRingback() {
    const fakes = voicemailFakes();
    const ringbackStop = vi.fn(() => {
      fakes.log.push("ringback-stop");
    });
    const playRingback = vi.fn(() => ({ stop: ringbackStop }));
    setPresence({ callState: "Idle", dial: vi.fn(), hangup: vi.fn() });
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    const ui = () => (
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={vi.fn(() => ({ stop: vi.fn() }))}
        playDialTone={() => ({ stop: vi.fn() })}
        playRingback={playRingback}
        micStatus="ok"
        voicemail={fakes.deps}
      />
    );
    const view = render(ui());
    await screen.findByText(/no saved contacts yet/i);
    const setLine = (callState: PresenceState["callState"]) => {
      setPresence({ callState });
      view.rerender(ui());
    };
    return { ...fakes, playRingback, ringbackStop, setLine, view };
  }

  /** Key in 10002 and lift the receiver, which places the call (PR-G3). */
  function placeCall(): void {
    for (const key of ["1", "0", "0", "0", "2"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${key}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
  }

  it("plays the ringback once this browser's call goes Dialing", async () => {
    const t = await renderHomeWithRingback();
    placeCall();
    expect(t.playRingback).not.toHaveBeenCalled();

    t.setLine("Dialing");
    expect(t.playRingback).toHaveBeenCalledTimes(1);
    expect(t.ringbackStop).not.toHaveBeenCalled();
  });

  it("stays silent when a housemate's call puts the line in Dialing", async () => {
    const t = await renderHomeWithRingback();
    t.setLine("Dialing");
    expect(t.playRingback).not.toHaveBeenCalled();
  });

  it.each(["Active", "Busy", "Idle"] as const)(
    "stops the ringback when the line goes %s",
    async (to) => {
      const t = await renderHomeWithRingback();
      placeCall();
      t.setLine("Dialing");
      t.setLine(to);
      expect(t.ringbackStop).toHaveBeenCalledTimes(1);
    },
  );

  it("stops the ringback on MACHINE_ANSWERED, before the greeting plays", async () => {
    const t = await renderHomeWithRingback();
    placeCall();
    t.setLine("Dialing");

    act(() => {
      presenceSignals.value.onMachineAnswered?.(machineAnswered());
    });
    await act(async () => {
      await t.clock.flush();
    });

    expect(t.ringbackStop).toHaveBeenCalledTimes(1);
    expect(t.log.indexOf("ringback-stop")).toBeLessThan(
      t.log.indexOf("greeting"),
    );
    expect(t.log).toContain("greeting");
  });

  it("stops the ringback when the caller hangs up", async () => {
    const t = await renderHomeWithRingback();
    placeCall();
    t.setLine("Dialing");

    fireEvent.click(screen.getByRole("button", { name: /hang up/i }));
    expect(t.ringbackStop).toHaveBeenCalled();
  });

  it("stops the ringback on unmount", async () => {
    const t = await renderHomeWithRingback();
    placeCall();
    t.setLine("Dialing");

    t.view.unmount();
    expect(t.ringbackStop).toHaveBeenCalled();
  });
});

describe("HomeScreen home name and caller ID (PR-G7)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  async function renderNamedHome(homeName: string): Promise<void> {
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    render(
      <HomeScreen
        member={MEMBER}
        homeName={homeName}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
  }

  it("never shows a house key on the home screen", async () => {
    await renderNamedHome("The Addams");
    expect(screen.queryByText(/house key/i)).not.toBeInTheDocument();
  });

  it.each([
    {
      name: "a named caller shows name and number",
      fromName: "The Munsters",
      want: "Call from The Munsters (10002)",
    },
    {
      name: "an unnamed caller shows the number alone",
      fromName: "",
      want: "Call from 10002",
    },
  ])("$name while ringing, cleared by STOP_RING", async (tc) => {
    setPresence({ callState: "Ringing" });
    await renderNamedHome("The Addams");
    expect(screen.queryByTestId("caller-id")).not.toBeInTheDocument();

    act(() => {
      presenceSignals.value.onRing?.(10002, tc.fromName);
    });
    expect(screen.getByTestId("caller-id")).toHaveTextContent(tc.want);

    act(() => {
      presenceSignals.value.onStopRing?.();
    });
    expect(screen.queryByTestId("caller-id")).not.toBeInTheDocument();
  });
});

describe("HomeScreen answering machine (PR-G5)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  it("renders the answering machine for this home next to the phone", async () => {
    await renderHome();

    // On a wide screen the machine is the default right-column device, shown
    // beside the phone (PR-H5).
    const machine = screen.getByRole("region", { name: /answering machine/i });
    expect(machine).toBeVisible();
    expect(
      screen.getByRole("region", { name: /retro handset/i }),
    ).toBeVisible();
    expect(
      within(machine).getByRole("button", { name: /record greeting/i }),
    ).toBeInTheDocument();
    expect(api.listMessages).toHaveBeenCalledWith(MEMBER.homeNumber);
  });

  it("lights the lamp and re-fetches the inbox on a MESSAGE_WAITING push", async () => {
    await renderHome();
    await screen.findByText(/no messages yet/i);
    expect(
      screen.getByRole("status", { name: /no messages waiting/i }),
    ).toHaveAttribute("data-waiting", "false");

    vi.mocked(api.listMessages).mockResolvedValue([
      {
        id: "v1",
        homeNumber: MEMBER.homeNumber,
        fromHome: 10002,
        played: false,
        createdAt: "2026-10-31T21:41:00Z",
      },
    ]);
    act(() => {
      presenceSignals.value.onMessageWaiting?.(true);
    });

    expect(await screen.findByText("From 10002")).toBeInTheDocument();
    expect(
      screen.getByRole("status", { name: /you have messages waiting/i }),
    ).toHaveAttribute("data-waiting", "true");
    expect(api.listMessages).toHaveBeenCalledTimes(2);
  });
});

describe("HomeScreen header (PR-G6)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  async function renderHeader(homeName: string): Promise<HTMLElement> {
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    render(
      <HomeScreen
        member={MEMBER}
        homeName={homeName}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
    const header = screen.getByText(/signed in as alice/i).closest("header");
    if (!header) {
      throw new Error("home header not found");
    }
    return header;
  }

  it.each([
    {
      name: "a named home shows its name and number",
      homeName: "The Addams",
      heading: "The Addams",
    },
    {
      name: "an unnamed home shows only its number",
      homeName: "",
      heading: "Home 10001",
    },
  ])("$name", async (tc) => {
    const header = await renderHeader(tc.homeName);
    expect(
      within(header).getByRole("heading", { name: tc.heading }),
    ).toBeInTheDocument();
    // The number appears exactly once: under the name, or as the heading.
    expect(within(header).getAllByText(/home 10001/i)).toHaveLength(1);
    expect(within(header).getByText("Signed in as Alice")).toBeInTheDocument();
  });

  it("puts the Leave Home button in the header", async () => {
    const header = await renderHeader("The Addams");
    expect(
      within(header).getByRole("button", { name: /leave home/i }),
    ).toBeInTheDocument();
  });
});

describe("HomeScreen status area (PR-G6)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({
      whosHome: [],
      onTheLine: [],
      callState: "Idle",
      audioBlocked: false,
      audioError: null,
    });
  });

  /** The status area's messages, top to bottom, by test id (or class for the
   * line-state readout, which has none). */
  function statusOrder(): string[] {
    return Array.from(screen.getByTestId("home-status").children).map(
      (el) => el.getAttribute("data-testid") ?? el.className,
    );
  }

  async function renderStatus(
    over: Partial<PresenceState>,
    extra: { voicemail?: Parameters<typeof HomeScreen>[0]["voicemail"] } = {},
  ): Promise<void> {
    setPresence(over);
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={vi.fn(() => ({ stop: vi.fn() }))}
        micStatus="insecure-origin"
        voicemail={extra.voicemail}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
  }

  it("shows only the line state on a quiet line", async () => {
    setPresence({ callState: "Idle" });
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        micStatus="ok"
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
    expect(statusOrder()).toEqual(["call-state"]);
  });

  it("orders mic, audio error, enable audio, busy, shared line, line state", async () => {
    await renderStatus({
      callState: "Busy",
      audioError: "connect",
      audioBlocked: true,
    });
    expect(statusOrder()).toEqual([
      "mic-warning",
      "audio-error",
      "enable-audio",
      "busy-signal",
      "shared-line-note",
      "call-state",
    ]);
  });

  it("puts caller ID after the warnings and before the shared-line note", async () => {
    await renderStatus({ callState: "Ringing" });
    act(() => {
      presenceSignals.value.onRing?.(10002, "The Munsters");
    });
    expect(statusOrder()).toEqual([
      "mic-warning",
      "caller-id",
      "shared-line-note",
      "call-state",
    ]);
  });

  it("puts voicemail progress after the warnings and before the shared-line note", async () => {
    const fakes = voicemailFakes();
    // Leave the mic check to HomeScreen so the flow stops at the mic notice.
    const { micStatus: _mic, ...seams } = fakes.deps;
    void _mic;
    await renderStatus({ callState: "Dialing" }, { voicemail: seams });
    act(() => {
      presenceSignals.value.onMachineAnswered?.(machineAnswered());
    });
    expect(statusOrder()).toEqual([
      "mic-warning",
      "voicemail-panel",
      "shared-line-note",
      "call-state",
    ]);
  });
});

describe("HomeScreen home settings (PR-H4)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  async function renderWithSettings(): Promise<{
    onHomeNameChange: ReturnType<typeof vi.fn>;
    onSessionRevoked: ReturnType<typeof vi.fn>;
  }> {
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    const onHomeNameChange = vi.fn();
    const onSessionRevoked = vi.fn();
    render(
      <HomeScreen
        member={MEMBER}
        homeName="The Addams"
        onLeaveHome={vi.fn()}
        onHomeNameChange={onHomeNameChange}
        onSessionRevoked={onSessionRevoked}
        playTransition={vi.fn()}
      />,
    );
    await screen.findByText(/no saved contacts yet/i);
    return { onHomeNameChange, onSessionRevoked };
  }

  it("Configure home swaps the phone for the settings view and Back returns", async () => {
    await renderWithSettings();
    const header = screen.getByText(/signed in as alice/i).closest("header");
    fireEvent.click(
      within(header as HTMLElement).getByRole("button", {
        name: /configure home/i,
      }),
    );

    expect(
      screen.getByRole("heading", { name: /configure home/i }),
    ).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: /^home name$/i })).toHaveValue(
      "The Addams",
    );
    // The phone is hidden, not gone: the status area stays visible.
    expect(
      screen.queryByRole("region", { name: /retro handset/i }),
    ).not.toBeInTheDocument();
    expect(screen.getByTestId("home-status")).toBeVisible();
    // Leave Home stays in the header.
    expect(
      within(header as HTMLElement).getByRole("button", {
        name: /leave home/i,
      }),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /back to the phone/i }));
    expect(
      screen.queryByRole("heading", { name: /configure home/i }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole("region", { name: /retro handset/i }),
    ).toBeInTheDocument();
  });

  it("an incoming ring brings the phone back from settings", async () => {
    await renderWithSettings();
    fireEvent.click(screen.getByRole("button", { name: /configure home/i }));
    act(() => {
      presenceSignals.value.onRing?.(10002, "The Munsters");
    });
    expect(
      screen.queryByRole("heading", { name: /configure home/i }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole("region", { name: /retro handset/i }),
    ).toBeInTheDocument();
  });

  it("passes HOME_UPDATED and SESSION_REVOKED to the app", async () => {
    const logoutSpy = vi.spyOn(api, "logout").mockResolvedValue(undefined);
    const { onHomeNameChange, onSessionRevoked } = await renderWithSettings();
    act(() => {
      presenceSignals.value.onHomeUpdated?.("The Munsters");
    });
    expect(onHomeNameChange).toHaveBeenCalledWith("The Munsters");

    act(() => {
      presenceSignals.value.onSessionRevoked?.("rekeyed");
    });
    expect(onSessionRevoked).toHaveBeenCalledTimes(1);
    // The revoked cookie is cleared too.
    expect(logoutSpy).toHaveBeenCalledTimes(1);
  });
});

describe("HomeScreen tabbed devices (PR-H5)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
  });

  const GRANDMA: api.Contact = {
    id: "c-1",
    homeNumber: MEMBER.homeNumber,
    name: "Grandma",
    number: 10002,
  };

  function message(id: string, played: boolean): api.Message {
    return {
      id,
      homeNumber: MEMBER.homeNumber,
      fromHome: 10002,
      played,
      createdAt: "2026-10-31T21:41:00Z",
    };
  }

  async function renderDevices(
    layout: "wide" | "narrow",
    contacts: api.Contact[] = [],
  ): Promise<void> {
    vi.spyOn(api, "listContacts").mockResolvedValue(contacts);
    render(
      <HomeScreen
        member={MEMBER}
        onLeaveHome={vi.fn()}
        playTransition={vi.fn()}
        playSound={vi.fn(() => ({ stop: vi.fn() }))}
        layout={layout}
      />,
    );
    if (contacts.length === 0) {
      await screen.findByText(/no saved contacts yet/i);
    } else {
      await screen.findByText(contacts[0].name);
    }
  }

  const phone = () => screen.getByLabelText(/retro handset/i);
  const machine = () =>
    screen
      .getByRole("heading", { name: /^answering machine$/i, hidden: true })
      .closest("section") as HTMLElement;
  const phonebook = () =>
    screen
      .getByRole("heading", { name: /^phonebook$/i, hidden: true })
      .closest("section") as HTMLElement;
  const tabNames = () =>
    screen.getAllByRole("tab").map((t) => t.getAttribute("aria-label"));
  const selectedTab = () =>
    screen
      .getAllByRole("tab")
      .find((t) => t.getAttribute("aria-selected") === "true");

  it("wide: the phone stays on the left and folder tabs pick the right-column device", async () => {
    await renderDevices("wide");

    expect(tabNames()).toEqual(["Answering machine", "Phone book"]);
    expect(selectedTab()).toHaveAccessibleName("Answering machine");
    expect(phone()).toBeVisible();
    expect(machine()).toBeVisible();
    expect(phonebook()).not.toBeVisible();

    fireEvent.click(screen.getByRole("tab", { name: "Phone book" }));
    expect(phone()).toBeVisible();
    expect(machine()).not.toBeVisible();
    expect(phonebook()).toBeVisible();
    // The phone is never a tab panel on a wide screen.
    expect(phone().closest('[role="tabpanel"]')).toBeNull();
    expect(
      screen.getByRole("tabpanel", { name: "Phone book" }),
    ).toContainElement(phonebook());
  });

  it("narrow: a bottom tab bar shows one device at a time, Phone first", async () => {
    await renderDevices("narrow");

    expect(tabNames()).toEqual(["Phone", "Messages", "Phone book"]);
    expect(selectedTab()).toHaveAccessibleName("Phone");
    expect(phone()).toBeVisible();
    expect(machine()).not.toBeVisible();
    expect(phonebook()).not.toBeVisible();

    fireEvent.click(screen.getByRole("tab", { name: "Messages" }));
    expect(phone()).not.toBeVisible();
    expect(machine()).toBeVisible();
    expect(phonebook()).not.toBeVisible();
  });

  it("follows the tabs pattern: roving tabIndex and arrow, Home, End keys", async () => {
    await renderDevices("narrow");
    const tablist = screen.getByRole("tablist", { name: /devices/i });
    const tab = (name: string) => screen.getByRole("tab", { name });

    expect(tab("Phone")).toHaveAttribute("tabindex", "0");
    expect(tab("Messages")).toHaveAttribute("tabindex", "-1");
    expect(tab("Phone")).toHaveAttribute(
      "aria-controls",
      screen.getByRole("tabpanel", { name: "Phone" }).id,
    );

    tab("Phone").focus();
    fireEvent.keyDown(tablist, { key: "ArrowRight" });
    expect(tab("Messages")).toHaveAttribute("aria-selected", "true");
    expect(tab("Messages")).toHaveFocus();
    expect(tab("Messages")).toHaveAttribute("tabindex", "0");
    expect(machine()).toBeVisible();

    fireEvent.keyDown(tablist, { key: "End" });
    expect(tab("Phone book")).toHaveFocus();
    expect(phonebook()).toBeVisible();

    // Right from the last tab wraps to the first.
    fireEvent.keyDown(tablist, { key: "ArrowRight" });
    expect(tab("Phone")).toHaveFocus();

    fireEvent.keyDown(tablist, { key: "ArrowLeft" });
    expect(tab("Phone book")).toHaveAttribute("aria-selected", "true");

    fireEvent.keyDown(tablist, { key: "Home" });
    expect(tab("Phone")).toHaveAttribute("aria-selected", "true");
    expect(phone()).toBeVisible();
  });

  it("badges the machine tab with the unplayed count", async () => {
    vi.mocked(api.listMessages).mockResolvedValue([
      message("v1", false),
      message("v2", false),
      message("v3", true),
    ]);
    await renderDevices("wide");

    const tab = await screen.findByRole("tab", {
      name: "Answering machine, 2 new",
    });
    expect(screen.getByTestId("device-tab-badge-machine")).toHaveTextContent(
      "2",
    );

    // Playing one message lowers the count.
    fireEvent.click(
      within(machine()).getAllByRole("button", { name: /play message/i })[0],
    );
    expect(tab).toHaveAccessibleName("Answering machine, 1 new");
  });

  it("badges the narrow Messages tab, and shows no badge with nothing new", async () => {
    vi.mocked(api.listMessages).mockResolvedValue([message("v1", false)]);
    await renderDevices("narrow");
    expect(
      await screen.findByRole("tab", { name: "Messages, 1 new" }),
    ).toBeInTheDocument();
  });

  it("shows a plain badge from MESSAGE_WAITING before the inbox loads", async () => {
    vi.mocked(api.listMessages).mockReturnValue(new Promise(() => undefined));
    await renderDevices("wide");
    expect(
      screen.getByRole("tab", { name: "Answering machine" }),
    ).toBeVisible();

    act(() => {
      presenceSignals.value.onMessageWaiting?.(true);
    });
    expect(
      screen.getByRole("tab", { name: "Answering machine, new messages" }),
    ).toBeInTheDocument();
    expect(screen.getByTestId("device-tab-badge-machine")).toHaveTextContent(
      "",
    );
  });

  it("starts on the remembered device and remembers each choice", async () => {
    window.localStorage.setItem("partyline.deviceTab", "phonebook");
    await renderDevices("wide");

    expect(selectedTab()).toHaveAccessibleName("Phone book");
    expect(phonebook()).toBeVisible();

    fireEvent.click(screen.getByRole("tab", { name: "Answering machine" }));
    expect(window.localStorage.getItem("partyline.deviceTab")).toBe("machine");
  });

  it("starts on the answering machine when unplayed messages wait, over the remembered choice", async () => {
    window.localStorage.setItem("partyline.deviceTab", "phonebook");
    vi.mocked(api.listMessages).mockResolvedValue([message("v1", false)]);
    await renderDevices("wide");

    const tab = await screen.findByRole("tab", {
      name: "Answering machine, 1 new",
    });
    expect(tab).toHaveAttribute("aria-selected", "true");
    expect(machine()).toBeVisible();
    // The override is not a member choice, so the stored choice stays.
    expect(window.localStorage.getItem("partyline.deviceTab")).toBe(
      "phonebook",
    );
  });

  it("narrow: an incoming ring switches to the Phone tab", async () => {
    await renderDevices("narrow");
    fireEvent.click(screen.getByRole("tab", { name: "Phone book" }));
    expect(phone()).not.toBeVisible();

    act(() => {
      presenceSignals.value.onRing?.(10002, "The Munsters");
    });
    expect(selectedTab()).toHaveAccessibleName("Phone");
    expect(phone()).toBeVisible();
  });

  it("narrow: dialing from the phone book switches to the Phone tab", async () => {
    const dial = vi.fn();
    setPresence({ dial });
    await renderDevices("narrow", [GRANDMA]);
    fireEvent.click(screen.getByRole("tab", { name: "Phone book" }));

    fireEvent.click(screen.getByRole("button", { name: "Dial Grandma" }));
    expect(dial).toHaveBeenCalledWith(10002);
    expect(selectedTab()).toHaveAccessibleName("Phone");
    expect(phone()).toBeVisible();
  });

  it("wide: a ring and a phone-book dial hide nothing", async () => {
    await renderDevices("wide", [GRANDMA]);
    fireEvent.click(screen.getByRole("tab", { name: "Phone book" }));

    act(() => {
      presenceSignals.value.onRing?.(10003, "The Addams");
    });
    fireEvent.click(screen.getByRole("button", { name: "Dial Grandma" }));
    expect(phone()).toBeVisible();
    expect(phonebook()).toBeVisible();
    expect(selectedTab()).toHaveAccessibleName("Phone book");
  });

  it("keeps a hidden device mounted with its state", async () => {
    await renderDevices("wide");
    fireEvent.click(screen.getByRole("tab", { name: "Phone book" }));
    const name = within(phonebook()).getByRole("textbox", { name: /name/i });
    fireEvent.change(name, { target: { value: "Gran" } });

    fireEvent.click(screen.getByRole("tab", { name: "Answering machine" }));
    // Hidden, not unmounted: the same input still holds the half-typed name.
    expect(name).toBeInTheDocument();
    expect(name).not.toBeVisible();

    fireEvent.click(screen.getByRole("tab", { name: "Phone book" }));
    expect(name).toBeVisible();
    expect(name).toHaveValue("Gran");
  });

  it("settings replace the devices and the tabs come back on Back", async () => {
    await renderDevices("narrow");
    fireEvent.click(screen.getByRole("tab", { name: "Phone book" }));

    fireEvent.click(screen.getByRole("button", { name: /configure home/i }));
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    expect(screen.getByTestId("presence-strip")).not.toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: /back to the phone/i }));
    expect(selectedTab()).toHaveAccessibleName("Phone book");
    expect(phonebook()).toBeVisible();
  });
});
