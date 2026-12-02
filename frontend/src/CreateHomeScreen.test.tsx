import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CreateHomeScreen, MAX_HOME_NAME_LEN } from "./CreateHomeScreen";
import { ApiError } from "./lib/api";
import * as api from "./lib/api";
import {
  generateHouseKey,
  groupHouseKeyInput,
  isValidHouseKey,
} from "./lib/format";

/** A deterministic random source: fills the 4 key bytes with 0x13 0xA4 0xB8 0x2F. */
const fixedFill = (bytes: Uint8Array): Uint8Array => {
  bytes.set([0x13, 0xa4, 0xb8, 0x2f]);
  return bytes;
};

function renderScreen(
  over: Partial<Parameters<typeof CreateHomeScreen>[0]> = {},
) {
  const props = {
    onCreated: vi.fn(),
    onBack: vi.fn(),
    randomFill: fixedFill,
    copyText: vi.fn(async () => {}),
    ...over,
  };
  render(<CreateHomeScreen {...props} />);
  return props;
}

function fill(name: string, key: string): void {
  fireEvent.change(screen.getByLabelText(/home name/i), {
    target: { value: name },
  });
  fireEvent.change(screen.getByLabelText(/house key/i), {
    target: { value: key },
  });
}

describe("house key helpers", () => {
  it.each([
    { key: "13A4B82F", valid: true },
    { key: "13a4-b82f", valid: true },
    { key: "13A4B82G", valid: false },
    { key: "13A4B82", valid: false },
    { key: "13A4B82F0", valid: false },
    { key: "", valid: false },
  ])("isValidHouseKey($key) is $valid", ({ key, valid }) => {
    expect(isValidHouseKey(key)).toBe(valid);
  });

  it.each([
    { typed: "13a", want: "13A" },
    { typed: "13a4", want: "13A4" },
    { typed: "13a4b", want: "13A4-B" },
    { typed: "13A4-B82F", want: "13A4-B82F" },
    { typed: "13A4B82F99", want: "13A4-B82F" },
  ])("groups typed $typed as $want", ({ typed, want }) => {
    expect(groupHouseKeyInput(typed)).toBe(want);
  });

  it("generates 8 uppercase hex characters from the random bytes", () => {
    expect(generateHouseKey(fixedFill)).toBe("13A4B82F");
    expect(generateHouseKey()).toMatch(/^[0-9A-F]{8}$/);
  });
});

describe("CreateHomeScreen", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("explains what a home is and warns that the key is shown only here", () => {
    renderScreen();
    expect(
      screen.getByText(/one shared phone number and one shared house key/i),
    ).toBeInTheDocument();
    expect(screen.getByText(/no personal accounts/i)).toBeInTheDocument();
    expect(screen.getByText(/will not be shown again/i)).toBeInTheDocument();
  });

  it("Generate key fills the field grouped as XXXX-XXXX and copy writes it", async () => {
    const props = renderScreen();
    fireEvent.click(screen.getByRole("button", { name: /generate key/i }));
    expect(screen.getByLabelText(/house key/i)).toHaveValue("13A4-B82F");

    fireEvent.click(screen.getByRole("button", { name: /copy key/i }));
    await waitFor(() =>
      expect(props.copyText).toHaveBeenCalledWith("13A4-B82F"),
    );
    expect(await screen.findByText(/key copied/i)).toBeInTheDocument();
  });

  it.each([
    {
      name: "an empty name",
      homeName: "   ",
      key: "13A4B82F",
      error: /home name must be 1.50 characters/i,
    },
    {
      name: "a name over 50 characters",
      homeName: "a".repeat(MAX_HOME_NAME_LEN + 1),
      key: "13A4B82F",
      error: /home name must be 1.50 characters/i,
    },
    {
      name: "a short key",
      homeName: "The Addams",
      key: "13A4",
      error: /8 characters, 0.9 and A.F/i,
    },
    {
      name: "a non-hex key",
      homeName: "The Addams",
      key: "13A4B82G",
      error: /8 characters, 0.9 and A.F/i,
    },
  ])("rejects $name before calling the backend", ({ homeName, key, error }) => {
    const createSpy = vi.spyOn(api, "createHome");
    renderScreen();
    fill(homeName, key);
    fireEvent.click(screen.getByRole("button", { name: /^create home$/i }));
    expect(screen.getByRole("alert")).toHaveTextContent(error);
    expect(createSpy).not.toHaveBeenCalled();
  });

  it("creates the home with the trimmed name and canonical key, then shows the new number", async () => {
    const createSpy = vi.spyOn(api, "createHome").mockResolvedValue({
      homeNumber: 48213,
      key: "13A4B82F",
      homeName: "The Addams",
    });
    const props = renderScreen();
    fill("  The Addams  ", "13a4-b82f");
    fireEvent.click(screen.getByRole("button", { name: /^create home$/i }));

    expect(await screen.findByTestId("new-home-number")).toHaveTextContent(
      "48213",
    );
    expect(createSpy).toHaveBeenCalledWith("The Addams", "13A4B82F");
    // Auto-login already happened server-side; Continue moves on.
    expect(props.onCreated).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: /continue/i }));
    expect(props.onCreated).toHaveBeenCalledWith(48213, "The Addams");
  });

  it("surfaces a backend rejection and stays on the form", async () => {
    vi.spyOn(api, "createHome").mockRejectedValue(
      new ApiError(
        400,
        "house key must be 8 characters, 0\u20139 and A\u2013F",
      ),
    );
    const props = renderScreen();
    fill("The Addams", "13A4B82F");
    fireEvent.click(screen.getByRole("button", { name: /^create home$/i }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /house key must be 8 characters/i,
    );
    expect(props.onCreated).not.toHaveBeenCalled();
  });

  it("Back to login leaves without creating", () => {
    const createSpy = vi.spyOn(api, "createHome");
    const props = renderScreen();
    fireEvent.click(screen.getByRole("button", { name: /back to login/i }));
    expect(props.onBack).toHaveBeenCalledTimes(1);
    expect(createSpy).not.toHaveBeenCalled();
  });
});
