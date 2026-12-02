import { act, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { formatHouseKey } from "./lib/format";
import { ApiError, type Member, type RestoredSession } from "./lib/api";
import type { PresenceSignalHandlers, PresenceState } from "./usePresence";

// Mock the api module so App's on-load whoami (and the identity re-resolve)
// are deterministic with no real network. Each test configures the resolved
// values before rendering.
vi.mock("./lib/api", async () => {
  const actual = await vi.importActual<typeof import("./lib/api")>("./lib/api");
  return {
    ...actual,
    whoami: vi.fn(),
    createHome: vi.fn(),
    identifyMember: vi.fn(),
    login: vi.fn(),
    logout: vi.fn(),
    updateSessionName: vi.fn(),
    listContacts: vi.fn(async () => []),
    listMessages: vi.fn(async () => []),
    fetchGreeting: vi.fn(async () => null),
  };
});

// The signal handlers the home screen last passed to usePresence, so a test
// can fire an inbound push (HOME_UPDATED, SESSION_REVOKED) like the socket.
const appSignals = vi.hoisted(() => ({
  value: {} as PresenceSignalHandlers,
}));

// Stub usePresence so landing on the home screen never opens a real WebSocket.
vi.mock("./usePresence", () => ({
  usePresence: (
    _home: number,
    _member: string,
    signals: PresenceSignalHandlers = {},
  ): PresenceState => {
    appSignals.value = signals;
    return {
      whosHome: [],
      callState: "Idle",
      onTheLine: [],
      dial: vi.fn(),
      pickup: vi.fn(),
      hangup: vi.fn(),
      audioBlocked: false,
      enableAudio: vi.fn(),
      audioError: null,
    };
  },
}));

// Import after the mocks are registered.
import { App } from "./App";
import * as api from "./lib/api";

const whoamiMock = vi.mocked(api.whoami);
const createHomeMock = vi.mocked(api.createHome);
const identifyMemberMock = vi.mocked(api.identifyMember);
const logoutMock = vi.mocked(api.logout);

describe("App session restore", () => {
  afterEach(() => {
    vi.clearAllMocks();
  });

  // Table-driven over the whoami outcome: a valid session with a remembered
  // name restores straight to the home screen without any prompt; a valid
  // session with no name lands on the "who are you?" step with the home
  // restored; an unauthenticated (401) whoami falls back to the create/login
  // screen (Req 18.3, 18.4, 18.5).
  it.each([
    {
      name: "valid session with remembered name lands on the home screen",
      session: {
        homeNumber: 10077,
        memberName: "Morticia",
        homeName: "The Addams",
      } as RestoredSession,
      member: {
        id: "m-1",
        homeNumber: 10077,
        name: "Morticia",
      } as Member,
      expectText: /signed in as morticia/i,
      // The restored home name reaches the header (PR-G7, PR-G6).
      expectHeading: "The Addams",
      expectNoPrompt: true,
    },
    {
      name: "valid session with no name lands on the identity step",
      session: { homeNumber: 10088, memberName: "" } as RestoredSession,
      member: null,
      expectText: /who are you\?/i,
      expectHeading: null,
      expectNoPrompt: false,
    },
  ])(
    "$name",
    async ({ session, member, expectText, expectHeading, expectNoPrompt }) => {
      whoamiMock.mockResolvedValue(session);
      if (member) {
        identifyMemberMock.mockResolvedValue(member);
      }

      render(<App />);

      expect(await screen.findByText(expectText)).toBeInTheDocument();
      if (expectHeading !== null) {
        expect(
          screen.getByRole("heading", { name: expectHeading }),
        ).toBeInTheDocument();
      }
      // The House Key prompt (the create/login screen) must never appear when a
      // session restored (Req 18.4).
      if (expectNoPrompt) {
        expect(screen.queryByText(/who are you\?/i)).not.toBeInTheDocument();
      }
      expect(screen.queryByLabelText(/house key/i)).not.toBeInTheDocument();
      expect(whoamiMock).toHaveBeenCalledTimes(1);
    },
  );

  it("shows the create/login screen when whoami is unauthenticated (401)", async () => {
    whoamiMock.mockRejectedValue(new ApiError(401, "not logged in"));

    render(<App />);

    // The login screen prompts for the house key; the home screen never shows.
    expect(await screen.findByLabelText(/house key/i)).toBeInTheDocument();
    expect(screen.queryByText(/signed in as/i)).not.toBeInTheDocument();
    expect(identifyMemberMock).not.toHaveBeenCalled();
  });

  // Table-driven over the restored member identity: whoever is logged in,
  // clicking "Leave Home" calls logout exactly once (revoking only this
  // browser's session, Req 18.6) AND clears the LOCAL identity for this
  // browser — the member's remembered name must no longer appear anywhere, and
  // the app returns to the create/login screen prompting for the House Key
  // (Req 18.7). This asserts the local identity is gone, not merely that the
  // screen changed.
  it.each([
    {
      name: "Morticia",
      homeNumber: 10077,
      memberId: "m-1",
    },
    {
      name: "Gomez",
      homeNumber: 10088,
      memberId: "m-2",
    },
  ])(
    "Leave Home revokes this browser's session and clears local identity for $name",
    async ({ name, homeNumber, memberId }) => {
      whoamiMock.mockResolvedValue({
        homeNumber,
        memberName: name,
      } as RestoredSession);
      identifyMemberMock.mockResolvedValue({
        id: memberId,
        homeNumber,
        name,
      } as Member);
      logoutMock.mockResolvedValue();

      render(<App />);
      // Restored straight onto the home screen with the local identity present.
      const welcome = new RegExp(`signed in as ${name}`, "i");
      await screen.findByText(welcome);

      const { fireEvent } = await import("@testing-library/react");
      fireEvent.click(screen.getByRole("button", { name: /leave home/i }));

      // Per-session logout fired exactly once (Req 18.6).
      await waitFor(() => expect(logoutMock).toHaveBeenCalledTimes(1));

      // Local identity is cleared for THIS browser: the create/login screen
      // (House Key prompt) is back, and the member's restored name no longer
      // appears anywhere in the UI (Req 18.7).
      expect(await screen.findByLabelText(/house key/i)).toBeInTheDocument();
      expect(screen.queryByText(welcome)).not.toBeInTheDocument();
      expect(screen.queryByText(name)).not.toBeInTheDocument();
      expect(screen.queryByText(/signed in as/i)).not.toBeInTheDocument();
    },
  );
});

describe("App create-home flow (PR-1 auto-login, PR-G7 form)", () => {
  afterEach(() => {
    vi.clearAllMocks();
    window.localStorage.clear();
  });

  it("goes login -> create screen -> new number -> identity -> home, never showing the key in the home", async () => {
    // Start logged out so the login screen renders.
    whoamiMock.mockRejectedValue(new ApiError(401, "not logged in"));
    createHomeMock.mockResolvedValue({
      homeNumber: 12345,
      key: "13A4B82F",
      homeName: "The Addams",
    });
    identifyMemberMock.mockResolvedValue({
      id: "m-1",
      homeNumber: 12345,
      name: "Wednesday",
    });
    vi.mocked(api.updateSessionName).mockResolvedValue(undefined);
    const { fireEvent } = await import("@testing-library/react");
    render(<App />);

    // The first screen is login only; "Create a home" switches screens
    // without creating anything.
    await screen.findByRole("button", { name: /enter home/i });
    fireEvent.click(screen.getByRole("button", { name: /create a home/i }));
    expect(createHomeMock).not.toHaveBeenCalled();

    fireEvent.change(await screen.findByLabelText(/home name/i), {
      target: { value: "The Addams" },
    });
    fireEvent.change(screen.getByLabelText(/house key/i), {
      target: { value: "13A4B82F" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^create home$/i }));

    // The new Home Number is shown on the create screen, then Continue goes
    // straight to the identity step (the create response logged us in).
    expect(await screen.findByTestId("new-home-number")).toHaveTextContent(
      "12345",
    );
    expect(createHomeMock).toHaveBeenCalledWith("The Addams", "13A4B82F");
    fireEvent.click(screen.getByRole("button", { name: /continue/i }));
    expect(await screen.findByText(/who are you\?/i)).toBeInTheDocument();
    expect(screen.queryByText(/13A4-B82F/)).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/your name/i), {
      target: { value: "Wednesday" },
    });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));
    const welcome = await screen.findByText(/signed in as wednesday/i);
    // The header carries the home name and number; the key is never shown in
    // the home.
    const header = welcome.closest("header");
    expect(header).not.toBeNull();
    expect(header).toHaveTextContent(/The Addams/);
    expect(header).toHaveTextContent(/Home 12345/);
    expect(screen.queryByText(/13A4-B82F/)).not.toBeInTheDocument();
    expect(screen.queryByText(/house key/i)).not.toBeInTheDocument();
  });

  it("Back to login returns to the login form", async () => {
    whoamiMock.mockRejectedValue(new ApiError(401, "not logged in"));
    const { fireEvent } = await import("@testing-library/react");
    render(<App />);

    await screen.findByRole("button", { name: /enter home/i });
    fireEvent.click(screen.getByRole("button", { name: /create a home/i }));
    fireEvent.click(
      await screen.findByRole("button", { name: /back to login/i }),
    );
    expect(
      await screen.findByRole("button", { name: /enter home/i }),
    ).toBeInTheDocument();
    expect(createHomeMock).not.toHaveBeenCalled();
  });
});

describe("App shell", () => {
  afterEach(() => {
    vi.clearAllMocks();
  });

  it("renders the Party Line title", async () => {
    whoamiMock.mockRejectedValue(new ApiError(401, "not logged in"));
    render(<App />);
    expect(
      await screen.findByRole("heading", { name: /party line/i }),
    ).toBeTruthy();
  });
});

describe("formatHouseKey", () => {
  // Standard table-driven Vitest (it.each) — the idiomatic approach for this
  // ecosystem; no property-based testing frameworks are used (per the plan).
  it.each([
    { key: "13A4B82F", want: "13A4-B82F" },
    { key: "C0FFEE42", want: "C0FF-EE42" },
    { key: "00000000", want: "0000-0000" },
    { key: "FFFFFFFF", want: "FFFF-FFFF" },
    // A hyphenated / lowercase input is normalized before grouping.
    { key: "13a4-b82f", want: "13A4-B82F" },
  ])("groups $key as $want", ({ key, want }) => {
    const formatted = formatHouseKey(key);
    expect(formatted).toBe(want);
    expect(formatted).toMatch(/^[0-9A-F]{4}-[0-9A-F]{4}$/);
    expect(formatted.replace("-", "")).toBe(
      key.replace(/[\s-]/g, "").toUpperCase(),
    );
  });
});

describe("App home settings pushes (PR-H4)", () => {
  afterEach(() => {
    vi.clearAllMocks();
  });

  async function restoreHome(): Promise<void> {
    whoamiMock.mockResolvedValue({
      homeNumber: 10077,
      memberName: "Morticia",
      homeName: "The Addams",
    } as RestoredSession);
    identifyMemberMock.mockResolvedValue({
      id: "m-1",
      homeNumber: 10077,
      name: "Morticia",
    } as Member);
    logoutMock.mockResolvedValue();
    render(<App />);
    await screen.findByText(/signed in as morticia/i);
  }

  it("updates the header when the home is renamed (HOME_UPDATED)", async () => {
    await restoreHome();
    act(() => {
      appSignals.value.onHomeUpdated?.("The Munsters");
    });
    expect(
      screen.getByRole("heading", { name: "The Munsters" }),
    ).toBeInTheDocument();
  });

  it("returns to login with a notice when the key was changed elsewhere (SESSION_REVOKED)", async () => {
    await restoreHome();
    act(() => {
      appSignals.value.onSessionRevoked?.("rekeyed");
    });
    expect(await screen.findByLabelText(/house key/i)).toBeInTheDocument();
    expect(
      screen.getByText("The house key was changed. Log in with the new key."),
    ).toBeInTheDocument();
    expect(screen.queryByText(/signed in as/i)).not.toBeInTheDocument();
  });
});
