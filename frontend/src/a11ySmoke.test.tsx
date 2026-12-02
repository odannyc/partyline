import { fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PresenceState } from "./usePresence";
import type { Member } from "./lib/api";
import * as api from "./lib/api";

// This file is the task 11.3 smoke + basic accessibility pass for the retro
// handset and its panels (Req 7.1 keyboard operability, Req 7.5 perceivable
// cues / distinct panels). It complements — never duplicates — the DialPad unit
// cases in DialPad.test.tsx: there the pad is exercised in isolation; here the
// whole handset/home surface is mounted and driven the way a keyboard user
// would.
//
// Everything is deterministic: the WebSocket-backed usePresence is stubbed, the
// network api calls are spied, and no real timers / audio / sockets run.

// Drive the two presence panels + call state from a controllable usePresence
// return so the smoke render never opens a real WebSocket. Outbound intents are
// spies so the keyboard-dial assertion can read them back.
const dialSpy = vi.fn();
const pickupSpy = vi.fn();
const hangupSpy = vi.fn();

const presenceReturn: { value: PresenceState } = {
  value: {
    whosHome: [],
    callState: "Idle",
    onTheLine: [],
    dial: dialSpy,
    pickup: pickupSpy,
    hangup: hangupSpy,
    audioBlocked: false,
    enableAudio: vi.fn(),
    audioError: null,
  },
};

vi.mock("./usePresence", () => ({
  usePresence: () => presenceReturn.value,
}));

// Import components after the mock is registered.
import { HomeScreen } from "./HomeScreen";

const MEMBER: Member = { id: "m-1", homeNumber: 10001, name: "Alice" };

function setPresence(over: Partial<PresenceState>): void {
  presenceReturn.value = { ...presenceReturn.value, ...over };
}

/**
 * Render the home screen with the network quiet (empty phonebook) and the
 * synthesized audio stubbed so no Web Audio runs. Waits for the sibling
 * Phonebook's async load to settle so its state update is flushed inside act().
 */
async function renderHome(): Promise<void> {
  vi.spyOn(api, "listContacts").mockResolvedValue([]);
  vi.spyOn(api, "listMessages").mockResolvedValue([]);
  vi.spyOn(api, "fetchGreeting").mockResolvedValue(null);
  render(
    <HomeScreen
      member={MEMBER}
      onLeaveHome={vi.fn()}
      playTransition={vi.fn()}
      playSound={vi.fn(() => ({ stop: vi.fn() }))}
    />,
  );
  await screen.findByText(/no saved contacts yet/i);
}

/** Resolve a panel <section> by its heading so the smoke assertions never
 * confuse one roster panel with another. */
function panelByHeading(name: RegExp): HTMLElement {
  const heading = screen.getByRole("heading", { name });
  const section = heading.closest("section");
  if (!section) {
    throw new Error(`panel section for ${String(name)} not found`);
  }
  return section;
}

describe("handset + panels smoke render (Req 7.1, 7.5)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
    dialSpy.mockClear();
    pickupSpy.mockClear();
    hangupSpy.mockClear();
  });

  it("mounts the home surface without crashing", async () => {
    await expect(renderHome()).resolves.toBeUndefined();
  });

  // Table-driven over the landmarks the retro handset surface must expose: the
  // handset section, the dial pad group with its display and keys, and the two
  // live presence panels + the phonebook. Each is located by role + accessible
  // name so the assertion is a real accessibility contract, not a class lookup.
  it.each([
    { what: "Retro handset section", role: "region", name: /retro handset/i },
    { what: "dial pad group", role: "group", name: /dial pad/i },
    { what: "Who's Home panel", role: "region", name: /who.s home/i },
    {
      what: "Who's On The Line panel",
      role: "region",
      name: /who.s on the line/i,
    },
    // The phone book sits behind its folder tab on a wide screen (PR-H5).
    {
      what: "Phonebook panel",
      role: "region",
      name: /phonebook/i,
      tab: /^phone book$/i,
    },
    {
      what: "answering machine",
      role: "region",
      name: /answering machine/i,
    },
  ] as const)("exposes the $what by role and accessible name", async (tc) => {
    await renderHome();
    if ("tab" in tc) {
      fireEvent.click(screen.getByRole("tab", { name: tc.tab }));
    }
    expect(screen.getByRole(tc.role, { name: tc.name })).toBeVisible();
  });

  it("renders the dial pad display and the full 0-9 keypad", async () => {
    await renderHome();
    const pad = screen.getByRole("group", { name: /dial pad/i });
    // The polite readout a keyboard user relies on to confirm what they typed.
    expect(within(pad).getByLabelText(/dialed number/i)).toBeInTheDocument();
    // All ten dialable digits are present and labeled.
    for (let d = 0; d <= 9; d += 1) {
      expect(
        within(pad).getByRole("button", { name: `Dial ${d}` }),
      ).toBeInTheDocument();
    }
  });

  it("keeps Who's Home and Who's On The Line as two distinct panels", async () => {
    setPresence({
      whosHome: [
        { id: "m-1", name: "Alice" },
        { id: "m-2", name: "Bob" },
      ],
      onTheLine: [{ id: "m-2", name: "Bob" }],
    });
    await renderHome();

    const home = panelByHeading(/who.s home/i);
    const line = panelByHeading(/who.s on the line/i);
    expect(home).not.toBe(line);
    // Alice is the signed-in member; her chip carries a readable "(you)".
    expect(
      within(home)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["Alice (you)", "Bob"]);
    // The presence strip above the phone holds both groups (PR-H2).
    const strip = screen.getByTestId("presence-strip");
    expect(strip).toContainElement(home);
    expect(strip).toContainElement(line);
    // The on-the-line roster is its own panel showing only the caller.
    const lineNames = within(line)
      .getAllByRole("listitem")
      .map((li) => li.textContent);
    expect(lineNames).toEqual(["Bob"]);
  });

  // The answering machine sits on the home screen next to the phone (PR-G5).
  // The inbox load is stubbed empty.
  it("mounts the answering machine with its landmark, lamp, counter, and keys", async () => {
    await renderHome();

    const machine = screen.getByRole("region", { name: /answering machine/i });
    // The message-waiting lamp and the counter are accessible statuses.
    expect(await within(machine).findByText(/no messages yet/i)).toBeVisible();
    expect(
      within(machine).getByLabelText(/no messages waiting/i),
    ).toBeInTheDocument();
    expect(
      within(machine).getByRole("status", { name: "0 messages, 0 new" }),
    ).toBeInTheDocument();
    expect(
      within(machine).getByRole("button", { name: /record greeting/i }),
    ).toBeInTheDocument();
  });
});

describe("keyboard dialing end-to-end on the handset (Req 7.1)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
    dialSpy.mockClear();
    pickupSpy.mockClear();
    hangupSpy.mockClear();
  });

  it("lifts the handset, types a 5-digit number, and sends on Enter", async () => {
    await renderHome();

    // The keyboard user lifts the handset first (still a natural flow); with
    // on-hook dialing (PR-C2) the pad would also accept input on-hook.
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));

    const pad = screen.getByRole("group", { name: /dial pad/i });
    // A keyboard user lands on the pad in one tab stop...
    pad.focus();
    expect(pad).toHaveFocus();

    // ...types the whole number without tabbing to each key...
    for (const key of ["1", "0", "0", "0", "2"]) {
      fireEvent.keyDown(pad, { key });
    }
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("10002");

    // ...and Enter commits the dial, flowing through HomeScreen.handleDial into
    // the presence dial intent with the typed number.
    fireEvent.keyDown(pad, { key: "Enter" });
    expect(dialSpy).toHaveBeenCalledWith(10002);
    // The persistent "Dialing XXXXX" indicator was removed (PR-D2 / D-PR-D2):
    // the "Line: {callState}" readout is now the single source of call
    // progress, so no separate dialing-target line is rendered.
    expect(screen.queryByText(/dialing 10002/i)).not.toBeInTheDocument();
  });

  // Table-driven over the erase keys (Req 7.1): both Backspace and Delete remove
  // the last typed digit from the pad group.
  it.each([{ eraseKey: "Backspace" }, { eraseKey: "Delete" }])(
    "erases the last digit with $eraseKey and never dials a short number",
    async ({ eraseKey }) => {
      await renderHome();
      // Lift the handset (on-hook dialing is also allowed now, PR-C2).
      fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
      const pad = screen.getByRole("group", { name: /dial pad/i });
      pad.focus();

      for (const key of ["1", "2", "3"]) {
        fireEvent.keyDown(pad, { key });
      }
      fireEvent.keyDown(pad, { key: eraseKey });
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("12");

      // Enter on an incomplete number must not dial.
      fireEvent.keyDown(pad, { key: "Enter" });
      expect(dialSpy).not.toHaveBeenCalled();
    },
  );
});

describe("focus and accessible-name reachability (Req 7.1)", () => {
  // jsdom does not compute real CSS :focus-visible outlines, so we assert the
  // STRUCTURAL accessibility contract — accessible names, roles, tab
  // reachability, and the hook button's aria-pressed — rather than pixel
  // outlines. The visible focus ring itself is a CSS :focus-visible rule
  // verified by inspection of index.css, not by jsdom.
  afterEach(() => {
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
    dialSpy.mockClear();
    pickupSpy.mockClear();
    hangupSpy.mockClear();
  });

  it("exposes the hook control with an accessible name and aria-pressed", async () => {
    await renderHome();
    // On-hook: the control reads "Lift handset" and is not pressed.
    const lift = screen.getByRole("button", { name: /lift handset/i });
    expect(lift).toHaveAttribute("aria-pressed", "false");

    // Lifting flips the control to "Hang up" with aria-pressed reflecting the
    // off-hook state — the state is conveyed to assistive tech, not just drawn.
    fireEvent.click(lift);
    const hangUp = screen.getByRole("button", { name: /hang up/i });
    expect(hangUp).toHaveAttribute("aria-pressed", "true");
  });

  it("can move focus to the dial pad group once the handset is lifted", async () => {
    await renderHome();
    // The pad is a reachable, focusable tab stop while the line is dialable —
    // on-hook or off-hook (PR-C2). Lifting is one way to get there.
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    const pad = screen.getByRole("group", { name: /dial pad/i });
    pad.focus();
    expect(pad).toHaveFocus();
    // Reachable in one tab stop.
    expect(pad).toHaveAttribute("tabindex", "0");
  });

  // Table-driven over the primary interactive controls: each is reachable by
  // role AND carries an accessible name, which is what a screen-reader /
  // keyboard user needs to operate the handset. The dial-pad controls are the
  // lift toggle, the `#` send key, the "Call" button (PR-C3), and the "Clear"
  // button (PR-G3).
  it.each([
    { name: /lift handset/i },
    { name: /place the call/i },
    { name: /^call$/i },
    { name: /^clear$/i },
    { name: /leave home/i },
    // Behind the phone book's folder tab on a wide screen (PR-H5).
    { name: /add contact/i, tab: /^phone book$/i },
  ] as const)("the $name control has an accessible name", async (tc) => {
    await renderHome();
    if ("tab" in tc) {
      fireEvent.click(screen.getByRole("tab", { name: tc.tab }));
    }
    expect(screen.getByRole("button", { name: tc.name })).toBeInTheDocument();
  });
});

describe("reduced-motion behavior (Req 7.5 / Req 7.1)", () => {
  // jsdom implements neither window.matchMedia nor CSS media-query evaluation,
  // so it cannot confirm that animations are actually suppressed under
  // prefers-reduced-motion: reduce — those `@media (prefers-reduced-motion)`
  // guards in index.css are verified by inspection, not by jsdom. What we CAN
  // verify here is the BEHAVIORAL contract: with a reduced-motion matchMedia
  // mock installed, the handset surface still renders and remains fully
  // operable (dialing works), i.e. nothing in the app breaks when it reads the
  // reduced-motion preference. We also prove the mock is consumed gracefully.
  const realMatchMedia = window.matchMedia;

  beforeEach(() => {
    // Provide a matchMedia mock that reports reduce for the reduced-motion
    // query (jsdom has none by default). matches is driven off the query so a
    // reader gets the honest answer for the reduced-motion media string.
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: /prefers-reduced-motion:\s*reduce/.test(query),
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    }));
  });

  afterEach(() => {
    window.matchMedia = realMatchMedia;
    vi.restoreAllMocks();
    setPresence({ whosHome: [], onTheLine: [], callState: "Idle" });
    dialSpy.mockClear();
  });

  it("reports reduce from the reduced-motion matchMedia mock", () => {
    const mql = window.matchMedia("(prefers-reduced-motion: reduce)");
    expect(mql.matches).toBe(true);
    // A non-matching query returns false, proving the mock is query-driven and
    // consumed gracefully rather than hard-coded.
    expect(window.matchMedia("(min-width: 99999px)").matches).toBe(false);
  });

  it("still renders the handset and dials under reduced motion", async () => {
    await renderHome();

    // The handset surface mounts under reduced motion with no motion-dependent
    // breakage.
    expect(
      screen.getByRole("region", { name: /retro handset/i }),
    ).toBeInTheDocument();

    // And it stays operable: lift the handset (lift-first, PR-B4), then a
    // keyboard dial still reaches the dial intent.
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    const pad = screen.getByRole("group", { name: /dial pad/i });
    pad.focus();
    for (const key of ["1", "0", "0", "0", "9"]) {
      fireEvent.keyDown(pad, { key });
    }
    fireEvent.keyDown(pad, { key: "Enter" });
    expect(dialSpy).toHaveBeenCalledWith(10009);
  });
});
