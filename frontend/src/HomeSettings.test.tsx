import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { HomeSettings } from "./HomeSettings";
import * as api from "./lib/api";
import { ApiError } from "./lib/api";
import { MAX_HOME_NAME_LEN } from "./lib/format";

/** Fills the 4 key bytes with 0xC0 0xFF 0xEE 0x42 -> "C0FFEE42". */
const fixedFill = (bytes: Uint8Array): Uint8Array => {
  bytes.set([0xc0, 0xff, 0xee, 0x42]);
  return bytes;
};

function renderSettings(
  over: Partial<Parameters<typeof HomeSettings>[0]> = {},
) {
  const props = {
    homeNumber: 10001,
    homeName: "The Addams",
    onHomeNameChange: vi.fn(),
    onBack: vi.fn(),
    randomFill: fixedFill,
    copyText: vi.fn(async () => {}),
    ...over,
  };
  render(<HomeSettings {...props} />);
  return props;
}

function fillKeys(current: string, next: string): void {
  fireEvent.change(screen.getByLabelText(/current house key/i), {
    target: { value: current },
  });
  fireEvent.change(screen.getByLabelText(/new house key/i), {
    target: { value: next },
  });
}

describe("HomeSettings home name", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("prefills the name, saves it trimmed, and reports the stored name", async () => {
    const renameSpy = vi
      .spyOn(api, "renameHome")
      .mockResolvedValue({ homeNumber: 10001, homeName: "The Munsters" });
    const props = renderSettings();
    const input = screen.getByRole("textbox", { name: /^home name$/i });
    expect(input).toHaveValue("The Addams");

    fireEvent.change(input, { target: { value: "  The Munsters " } });
    fireEvent.click(screen.getByRole("button", { name: /save name/i }));

    expect(await screen.findByText(/home name saved/i)).toBeInTheDocument();
    expect(renameSpy).toHaveBeenCalledWith(10001, "The Munsters");
    expect(props.onHomeNameChange).toHaveBeenCalledWith("The Munsters");
  });

  it.each([
    { name: "an empty name", value: "   " },
    {
      name: "a name over 50 characters",
      value: "a".repeat(MAX_HOME_NAME_LEN + 1),
    },
  ])("rejects $name before calling the backend", ({ value }) => {
    const renameSpy = vi.spyOn(api, "renameHome");
    renderSettings();
    fireEvent.change(screen.getByRole("textbox", { name: /^home name$/i }), {
      target: { value },
    });
    fireEvent.click(screen.getByRole("button", { name: /save name/i }));
    expect(screen.getByRole("alert")).toHaveTextContent(
      /home name must be 1.50 characters/i,
    );
    expect(renameSpy).not.toHaveBeenCalled();
  });

  it("Back to the phone calls onBack", () => {
    const props = renderSettings();
    fireEvent.click(screen.getByRole("button", { name: /back to the phone/i }));
    expect(props.onBack).toHaveBeenCalledTimes(1);
  });
});

describe("HomeSettings house key", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("generates a grouped new key, copies it, and warns to write it down", async () => {
    const props = renderSettings();
    expect(screen.getByText(/will not be shown again/i)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /generate key/i }));
    expect(screen.getByLabelText(/new house key/i)).toHaveValue("C0FF-EE42");
    fireEvent.click(screen.getByRole("button", { name: /copy key/i }));
    await waitFor(() =>
      expect(props.copyText).toHaveBeenCalledWith("C0FF-EE42"),
    );
    expect(await screen.findByText(/key copied/i)).toBeInTheDocument();
  });

  it.each([
    {
      name: "a missing current key",
      current: "",
      next: "C0FFEE42",
      error: /enter the current house key/i,
    },
    {
      name: "a bad new key",
      current: "13A4-B82F",
      next: "C0FF",
      error: /8 characters, 0.9 and A.F/i,
    },
  ])("rejects $name before asking to confirm", ({ current, next, error }) => {
    const rekeySpy = vi.spyOn(api, "rekeyHome");
    renderSettings();
    fillKeys(current, next);
    fireEvent.click(screen.getByRole("button", { name: /^change key$/i }));
    expect(screen.getByRole("alert")).toHaveTextContent(error);
    expect(
      screen.queryByText(/everyone else in this home will be logged out/i),
    ).not.toBeInTheDocument();
    expect(rekeySpy).not.toHaveBeenCalled();
  });

  it("asks to confirm, can cancel, and changes the key on confirm", async () => {
    const rekeySpy = vi.spyOn(api, "rekeyHome").mockResolvedValue(undefined);
    renderSettings();
    fillKeys("13a4-b82f", "c0ffee42");

    fireEvent.click(screen.getByRole("button", { name: /^change key$/i }));
    expect(
      screen.getByText(
        "Change the key? Everyone else in this home will be logged out.",
      ),
    ).toBeInTheDocument();
    expect(rekeySpy).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: /cancel/i }));
    expect(
      screen.queryByText(/everyone else in this home will be logged out/i),
    ).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /^change key$/i }));
    fireEvent.click(
      screen.getByRole("button", { name: /yes, change the key/i }),
    );
    expect(
      await screen.findByText(/house key changed to C0FF-EE42/i),
    ).toBeInTheDocument();
    expect(rekeySpy).toHaveBeenCalledWith(10001, "13A4B82F", "C0FFEE42");
    expect(screen.getByLabelText(/current house key/i)).toHaveValue("");
  });

  it.each([
    {
      name: "a wrong current key",
      err: new ApiError(401, "current house key is wrong"),
      want: /the current house key is wrong/i,
    },
    {
      name: "throttling",
      err: new ApiError(429, "too many attempts, slow down"),
      want: /too many attempts/i,
    },
  ])("explains $name", async ({ err, want }) => {
    vi.spyOn(api, "rekeyHome").mockRejectedValue(err);
    renderSettings();
    fillKeys("DEADBEEF", "C0FFEE42");
    fireEvent.click(screen.getByRole("button", { name: /^change key$/i }));
    fireEvent.click(
      screen.getByRole("button", { name: /yes, change the key/i }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(want);
    expect(screen.queryByText(/house key changed/i)).not.toBeInTheDocument();
  });
});
