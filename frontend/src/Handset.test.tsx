import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Handset } from "./Handset";
import { canDial } from "./lib/dialPolicy";
import type { CallStateValue } from "./lib/wsMessages";

describe("Handset", () => {
  it("renders the handset with a dial pad and a mechanical bell", () => {
    render(<Handset />);
    expect(
      screen.getByRole("region", { name: /retro handset/i }),
    ).toBeInTheDocument();
    expect(screen.getByLabelText(/dialed number/i)).toBeInTheDocument();
    expect(screen.getByRole("img", { name: /bell/i })).toBeInTheDocument();
  });

  it("starts on-hook and offers to lift the handset", () => {
    render(<Handset />);
    const handset = screen.getByRole("region", { name: /retro handset/i });
    expect(handset).toHaveAttribute("data-hook", "on-hook");
    expect(
      screen.getByRole("button", { name: /lift handset/i }),
    ).toHaveAttribute("aria-pressed", "false");
  });

  it("invokes onLift when the receiver is lifted on-hook", () => {
    const onLift = vi.fn();
    render(<Handset hook="on-hook" onLift={onLift} />);
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    expect(onLift).toHaveBeenCalledTimes(1);
  });

  it("invokes onHangUp when the receiver is set down off-hook", () => {
    const onHangUp = vi.fn();
    render(<Handset hook="off-hook" onHangUp={onHangUp} />);
    const hook = screen.getByRole("button", { name: /hang up/i });
    expect(hook).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(hook);
    expect(onHangUp).toHaveBeenCalledTimes(1);
  });

  // On-hook dialing (PR-C2, supersedes PR-B4's lift-first rule): the dial pad
  // is live ONLY while the shared line is Idle (PR-D1 shared-line lockout),
  // ON-HOOK OR OFF-HOOK. It is disabled on ANY non-Idle state — Dialing (a
  // housemate is already placing a call on the shared line), Ringing, Active,
  // and Busy — regardless of hook position.
  it.each<{
    hook: "on-hook" | "off-hook";
    callState: CallStateValue;
    enabled: boolean;
  }>([
    { hook: "off-hook", callState: "Idle", enabled: true },
    { hook: "off-hook", callState: "Dialing", enabled: false },
    { hook: "off-hook", callState: "Ringing", enabled: false },
    { hook: "off-hook", callState: "Active", enabled: false },
    { hook: "off-hook", callState: "Busy", enabled: false },
    // On-hook mirrors off-hook: only an Idle line enables the pad so digits can
    // be keyed in before placing the call; any non-Idle state locks it out.
    { hook: "on-hook", callState: "Idle", enabled: true },
    { hook: "on-hook", callState: "Dialing", enabled: false },
    { hook: "on-hook", callState: "Ringing", enabled: false },
    { hook: "on-hook", callState: "Active", enabled: false },
    { hook: "on-hook", callState: "Busy", enabled: false },
  ])(
    "dial pad enabled=$enabled when $hook on call state $callState",
    ({ hook, callState, enabled }) => {
      render(<Handset hook={hook} callState={callState} />);
      const key = screen.getByRole("button", { name: "Dial 1" });
      if (enabled) {
        expect(key).toBeEnabled();
      } else {
        expect(key).toBeDisabled();
      }
    },
  );

  it("accepts digit entry on-hook while the line is dialable (PR-C2)", () => {
    // Keying in a number before lifting the receiver is allowed now. canDial is
    // true for Idle, and the pad is enabled on-hook so digits land.
    expect(canDial("Idle")).toBe(true);
    const onDial = vi.fn();
    render(<Handset hook="on-hook" callState="Idle" onDial={onDial} />);
    const pad = screen.getByRole("group", { name: /dial pad/i });
    expect(pad).toHaveAttribute("tabindex", "0");
    for (const key of ["1", "0", "0", "0", "2"]) {
      fireEvent.keyDown(pad, { key });
    }
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("10002");
    // ...and the Call button places it even while on-hook.
    fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
    expect(onDial).toHaveBeenCalledWith(10002);
  });

  it("allows dialing while off-hook when placing a call", () => {
    // Off-hook on an Idle line accepts input — you lift, get a dial tone, dial,
    // then the Call button / # sends. (Only Idle is dialable per PR-D1.)
    const onDial = vi.fn();
    render(<Handset hook="off-hook" callState="Idle" onDial={onDial} />);
    for (const d of ["1", "0", "0", "0", "3"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /place the call/i }));
    expect(onDial).toHaveBeenCalledWith(10003);
  });

  it("the Call button places the call on-hook and off-hook (PR-C2, PR-C3)", () => {
    for (const hook of ["on-hook", "off-hook"] as const) {
      const onDial = vi.fn();
      const { unmount } = render(
        <Handset hook={hook} callState="Idle" onDial={onDial} />,
      );
      for (const d of ["1", "0", "0", "0", "9"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
      expect(onDial).toHaveBeenCalledWith(10009);
      unmount();
    }
  });

  // --- Hook switch and the dial pad (PR-G3) -------------------------------

  it("lifting with a complete number on an Idle line places the call instead of going off-hook", () => {
    const onDial = vi.fn();
    const onLift = vi.fn();
    render(
      <Handset
        hook="on-hook"
        callState="Idle"
        onDial={onDial}
        onLift={onLift}
      />,
    );
    for (const d of ["1", "0", "0", "2", "0"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    expect(onDial).toHaveBeenCalledWith(10020);
    expect(onLift).not.toHaveBeenCalled();
    // The dialed number stays visible (PR-C4).
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("10020");
  });

  it("lifting with an incomplete number just lifts the receiver", () => {
    const onDial = vi.fn();
    const onLift = vi.fn();
    render(
      <Handset
        hook="on-hook"
        callState="Idle"
        onDial={onDial}
        onLift={onLift}
      />,
    );
    for (const d of ["1", "0"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /lift handset/i }));
    expect(onLift).toHaveBeenCalledTimes(1);
    expect(onDial).not.toHaveBeenCalled();
  });

  it("hanging up clears a typed number that was never dialed", () => {
    const onHangUp = vi.fn();
    render(<Handset hook="off-hook" callState="Idle" onHangUp={onHangUp} />);
    for (const d of ["1", "0", "0"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /hang up/i }));
    expect(onHangUp).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
      "\u2013\u2013\u2013\u2013\u2013",
    );
  });
});
