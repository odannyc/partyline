import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { IdentityScreen } from "./IdentityScreen";
import { ApiError } from "./lib/api";
import * as api from "./lib/api";
import { recallName, rememberName } from "./lib/rememberedName";

describe("rememberedName", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  // Table-driven (it.each) — the idiomatic Vitest approach; no property-based
  // testing frameworks are used (per the plan).
  it.each([
    { home: 10001, name: "Alice", want: "Alice" },
    { home: 10002, name: "  Bob  ", want: "Bob" },
    { home: 10003, name: "Mary Jane", want: "Mary Jane" },
  ])("remembers $name for home $home as $want", ({ home, name, want }) => {
    rememberName(home, name);
    expect(recallName(home)).toBe(want);
  });

  it("scopes remembered names per home", () => {
    rememberName(10001, "Alice");
    rememberName(10002, "Bob");
    expect(recallName(10001)).toBe("Alice");
    expect(recallName(10002)).toBe("Bob");
  });

  it("returns empty string when nothing is remembered", () => {
    expect(recallName(99999)).toBe("");
  });

  it("clears the remembered name when given a blank name", () => {
    rememberName(10001, "Alice");
    rememberName(10001, "   ");
    expect(recallName(10001)).toBe("");
  });
});

describe("IdentityScreen", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("pre-fills the remembered name for the home", () => {
    rememberName(10001, "Alice");
    render(<IdentityScreen homeNumber={10001} onIdentified={() => {}} />);
    const input = screen.getByLabelText(/your name/i) as HTMLInputElement;
    expect(input.value).toBe("Alice");
  });

  it("rejects an empty name without calling the backend", async () => {
    const spy = vi.spyOn(api, "identifyMember");
    const onIdentified = vi.fn();
    render(<IdentityScreen homeNumber={10001} onIdentified={onIdentified} />);

    fireEvent.submit(screen.getByRole("button", { name: /enter home/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(/enter a name/i);
    expect(spy).not.toHaveBeenCalled();
    expect(onIdentified).not.toHaveBeenCalled();
  });

  // Length-boundary validation mirrors the backend (1..100 chars, PR-7). A
  // name of 100 chars submits; 101 is rejected inline before any network call.
  // Table-driven via it.each (no property-based testing frameworks, per plan).
  it.each([
    {
      label: "exactly 100 characters is accepted",
      length: 100,
      rejected: false,
    },
    { label: "101 characters is rejected inline", length: 101, rejected: true },
  ])("$label", async ({ length, rejected }) => {
    const value = "a".repeat(length);
    const spy = vi.spyOn(api, "identifyMember").mockResolvedValue({
      id: "member-1",
      homeNumber: 10001,
      name: value,
    });
    vi.spyOn(api, "updateSessionName").mockResolvedValue(undefined);
    const onIdentified = vi.fn();
    render(<IdentityScreen homeNumber={10001} onIdentified={onIdentified} />);

    // The input caps typed length at maxLength=100, so set the value
    // directly to exercise the over-length guard deterministically.
    const input = screen.getByLabelText(/your name/i) as HTMLInputElement;
    fireEvent.change(input, { target: { value } });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));

    if (rejected) {
      expect(await screen.findByRole("alert")).toHaveTextContent(
        /100 characters or fewer/i,
      );
      expect(spy).not.toHaveBeenCalled();
      expect(onIdentified).not.toHaveBeenCalled();
    } else {
      await waitFor(() => expect(onIdentified).toHaveBeenCalledTimes(1));
      expect(spy).toHaveBeenCalledWith(10001, value);
    }
  });

  it("caps the name input at 100 characters via maxLength", () => {
    render(<IdentityScreen homeNumber={10001} onIdentified={() => {}} />);
    const input = screen.getByLabelText(/your name/i) as HTMLInputElement;
    expect(input.maxLength).toBe(100);
  });

  it("identifies a member, remembers the name, persists it to the session, and advances", async () => {
    const spy = vi.spyOn(api, "identifyMember").mockResolvedValue({
      id: "member-1",
      homeNumber: 10001,
      name: "Alice",
    });
    const updateSpy = vi
      .spyOn(api, "updateSessionName")
      .mockResolvedValue(undefined);
    const onIdentified = vi.fn();
    render(<IdentityScreen homeNumber={10001} onIdentified={onIdentified} />);

    fireEvent.change(screen.getByLabelText(/your name/i), {
      target: { value: "  Alice  " },
    });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));

    await waitFor(() => expect(onIdentified).toHaveBeenCalledTimes(1));
    expect(spy).toHaveBeenCalledWith(10001, "Alice");
    expect(onIdentified).toHaveBeenCalledWith({
      id: "member-1",
      homeNumber: 10001,
      name: "Alice",
    });
    // The accepted (normalized) name is remembered for a return visit.
    expect(recallName(10001)).toBe("Alice");
    // And persisted onto this browser's session so a reload restores it
    // server-side (Req 18.10).
    await waitFor(() => expect(updateSpy).toHaveBeenCalledWith("Alice"));
  });

  it("surfaces a backend rejection as an alert", async () => {
    vi.spyOn(api, "identifyMember").mockRejectedValue(
      new ApiError(400, "please enter a name"),
    );
    const onIdentified = vi.fn();
    render(<IdentityScreen homeNumber={10001} onIdentified={onIdentified} />);

    fireEvent.change(screen.getByLabelText(/your name/i), {
      target: { value: "Alice" },
    });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /please enter a name/i,
    );
    expect(onIdentified).not.toHaveBeenCalled();
  });

  it("surfaces a backend too-long rejection as an alert", async () => {
    // A name that slips past the client guard (server is authoritative) still
    // surfaces the backend's 1..100 message (PR-7).
    vi.spyOn(api, "identifyMember").mockRejectedValue(
      new ApiError(400, "name must be 1\u2013100 characters"),
    );
    const onIdentified = vi.fn();
    render(<IdentityScreen homeNumber={10001} onIdentified={onIdentified} />);

    fireEvent.change(screen.getByLabelText(/your name/i), {
      target: { value: "Alice" },
    });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /1\u2013100 characters/i,
    );
    expect(onIdentified).not.toHaveBeenCalled();
  });
});

// PR-6 / D-PR-6: the per-home remembered name is a convenience cache that MUST
// survive logout. Logging out clears only the active in-memory identity (and
// the server session); it never clears the remembered-name store. Returning to
// the identity step for the same home therefore pre-fills the prior name.
describe("remembered name survives logout (PR-6)", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("pre-fills the previously entered name after a Leave Home round-trip", async () => {
    const home = 10001;
    vi.spyOn(api, "identifyMember").mockResolvedValue({
      id: "member-1",
      homeNumber: home,
      name: "Alice",
    });
    vi.spyOn(api, "updateSessionName").mockResolvedValue(undefined);

    // 1. Member identifies as "Alice" in home X — this remembers the name.
    const first = render(
      <IdentityScreen homeNumber={home} onIdentified={() => {}} />,
    );
    fireEvent.change(screen.getByLabelText(/your name/i), {
      target: { value: "Alice" },
    });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));
    await waitFor(() => expect(recallName(home)).toBe("Alice"));

    // 2. Leave Home: only in-memory state is dropped. We model logout by
    // unmounting the screen WITHOUT touching the remembered-name store — the
    // app/home-screen logout paths never clear it.
    first.unmount();
    expect(recallName(home)).toBe("Alice");

    // 3. Return to the identity step for the SAME home: the input pre-fills
    // "Alice" from the surviving cache.
    render(<IdentityScreen homeNumber={home} onIdentified={() => {}} />);
    const input = screen.getByLabelText(/your name/i) as HTMLInputElement;
    expect(input.value).toBe("Alice");
  });
});
