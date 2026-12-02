import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DialPad } from "./DialPad";
import type { DtmfKey, DtmfPlayer } from "./lib/transitionSounds";

// A short inter-digit timeout keeps the auto-dial tests fast; combined with
// fake timers it is driven deterministically, never waiting on the wall clock.
const SHORT_INTER_DIGIT_MS = 50;

// A fake DTMF player that records start/stop calls so the hold/release wiring
// is asserted without synthesizing real audio (PR-B6).
function makeFakeDtmf(): DtmfPlayer & {
  starts: DtmfKey[];
  stops: number;
} {
  const starts: DtmfKey[] = [];
  let stops = 0;
  return {
    start: (key: DtmfKey) => {
      starts.push(key);
    },
    stop: () => {
      stops += 1;
    },
    get starts() {
      return starts;
    },
    get stops() {
      return stops;
    },
  };
}

describe("DialPad", () => {
  it("accumulates pressed digits into the display", () => {
    render(<DialPad />);
    for (const d of ["1", "0", "0", "0", "1"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("10001");
  });

  it("caps entry at five digits", () => {
    render(<DialPad />);
    for (const d of ["1", "2", "3", "4", "5", "6", "7"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("12345");
  });

  it("keeps * inert and uses # as the send key, not a digit", () => {
    render(<DialPad />);
    // * is decorative/inert, so it stays disabled and never enters anything.
    expect(screen.getByRole("button", { name: "Dial *" })).toBeDisabled();
    // # is the "send" key — present and enabled, labeled as placing the call,
    // not a dialable digit.
    const send = screen.getByRole("button", { name: /place the call/i });
    expect(send).toBeEnabled();
    expect(send).toHaveTextContent("#");
  });

  it("renders Call and Clear buttons and no instruction text (PR-G3)", () => {
    render(<DialPad />);
    expect(screen.getByRole("button", { name: /^call$/i })).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: /^clear$/i }),
    ).toBeInTheDocument();
    expect(screen.queryByText(/type the five digits/i)).toBeNull();
    expect(
      screen.getByRole("group", { name: /dial pad/i }),
    ).not.toHaveAttribute("aria-describedby");
  });

  // --- Clear button (PR-G3) -----------------------------------------------

  it("Clear erases the whole entry and is disabled when there is nothing to erase", () => {
    render(<DialPad />);
    const clear = screen.getByRole("button", { name: /^clear$/i });
    expect(clear).toBeDisabled();
    for (const d of ["1", "0", "0"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    expect(clear).toBeEnabled();
    fireEvent.click(clear);
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
      "\u2013\u2013\u2013\u2013\u2013",
    );
    expect(clear).toBeDisabled();
  });

  it("Clear on a placed number starts a fresh entry (drops the committed flag)", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} />);
    for (const d of ["1", "0", "0", "1", "4"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
    fireEvent.click(screen.getByRole("button", { name: /^clear$/i }));
    // A new complete number dials normally afterwards.
    for (const d of ["2", "0", "0", "1", "5"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("20015");
    fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
    expect(onDial).toHaveBeenLastCalledWith(20015);
  });

  it("disables Clear while the pad is disabled", () => {
    render(<DialPad disabled />);
    expect(screen.getByRole("button", { name: /^clear$/i })).toBeDisabled();
  });

  // --- Call button (PR-C3) ------------------------------------------------

  it("places the call when the Call button is pressed on a complete number", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} />);
    for (const d of ["1", "0", "0", "0", "7"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
    expect(onDial).toHaveBeenCalledWith(10007);
  });

  it("Call button does nothing when the number is incomplete", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} />);
    for (const d of ["1", "0", "0"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
    expect(onDial).not.toHaveBeenCalled();
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("100");
  });

  it("disables the Call button while the pad is disabled", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} disabled />);
    expect(screen.getByRole("button", { name: /^call$/i })).toBeDisabled();
  });

  // All three triggers place the same staged number through dial(): the Call
  // button (PR-C3), the `#` send key, and the inter-digit auto-dial (PR-B4).
  it.each<{
    name: string;
    send: (interDigitMs: number) => void;
  }>([
    {
      name: "Call button",
      send: () => {
        fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
      },
    },
    {
      name: "# send key",
      send: () => {
        fireEvent.click(
          screen.getByRole("button", { name: /place the call/i }),
        );
      },
    },
    {
      name: "inter-digit auto-dial",
      send: (interDigitMs: number) => {
        act(() => vi.advanceTimersByTime(interDigitMs));
      },
    },
  ])("places the call via the $name", ({ name, send }) => {
    const usesTimers = name === "inter-digit auto-dial";
    if (usesTimers) {
      vi.useFakeTimers();
    }
    try {
      const onDial = vi.fn();
      render(<DialPad onDial={onDial} interDigitMs={SHORT_INTER_DIGIT_MS} />);
      for (const d of ["1", "0", "0", "0", "8"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      send(SHORT_INTER_DIGIT_MS);
      expect(onDial).toHaveBeenCalledWith(10008);
    } finally {
      if (usesTimers) {
        vi.runOnlyPendingTimers();
        vi.useRealTimers();
      }
    }
  });

  it("does not accept input or dial when disabled (on-hook)", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} disabled />);
    fireEvent.click(screen.getByRole("button", { name: "Dial 1" }));
    expect(screen.getByRole("button", { name: "Dial 1" })).toBeDisabled();
    expect(onDial).not.toHaveBeenCalled();
    // The send key is disabled too while on-hook.
    expect(
      screen.getByRole("button", { name: /place the call/i }),
    ).toBeDisabled();
  });

  // --- `#` sends immediately (PR-B4) --------------------------------------

  it("places the call immediately when # is pressed on a complete number", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} />);
    for (const d of ["1", "0", "0", "0", "2"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /place the call/i }));
    expect(onDial).toHaveBeenCalledWith(10002);
    // PR-C4: the dialed number stays visible after placing the call.
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("10002");
  });

  it("# does nothing when the number is incomplete", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} />);
    for (const d of ["1", "0"]) {
      fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /place the call/i }));
    expect(onDial).not.toHaveBeenCalled();
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("10");
  });

  // --- Inter-digit auto-dial (PR-B4) --------------------------------------

  describe("inter-digit auto-dial", () => {
    beforeEach(() => {
      vi.useFakeTimers();
    });
    afterEach(() => {
      vi.runOnlyPendingTimers();
      vi.useRealTimers();
    });

    it("auto-places the call after the inter-digit timeout on a complete number", () => {
      const onDial = vi.fn();
      render(<DialPad onDial={onDial} interDigitMs={SHORT_INTER_DIGIT_MS} />);
      for (const d of ["1", "0", "0", "0", "3"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      // Not yet — the member is still "pausing".
      expect(onDial).not.toHaveBeenCalled();
      // Wrapped in act() so the timer's setEntry("") re-render is flushed.
      act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS));
      expect(onDial).toHaveBeenCalledWith(10003);
      // PR-C4: the auto-dialed number stays visible after placing the call.
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
        "10003",
      );
      // ...and the auto-dial does not re-fire now that the number is placed.
      act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS * 5));
      expect(onDial).toHaveBeenCalledTimes(1);
    });

    it("does not auto-dial an incomplete number", () => {
      const onDial = vi.fn();
      render(<DialPad onDial={onDial} interDigitMs={SHORT_INTER_DIGIT_MS} />);
      for (const d of ["1", "0", "0"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS * 10));
      expect(onDial).not.toHaveBeenCalled();
    });

    it("resets the timer when another digit is entered (capped entry stays complete)", () => {
      const onDial = vi.fn();
      render(<DialPad onDial={onDial} interDigitMs={SHORT_INTER_DIGIT_MS} />);
      for (const d of ["1", "0", "0", "0", "4"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      // Pause partway through the timeout, then press another key: a 6th digit
      // is capped off but the entry change still re-arms the timer.
      act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS / 2));
      expect(onDial).not.toHaveBeenCalled();

      // Erasing and re-adding the last digit keeps the number complete and
      // resets the inter-digit timer.
      fireEvent.keyDown(screen.getByRole("group", { name: /dial pad/i }), {
        key: "Backspace",
      });
      fireEvent.click(screen.getByRole("button", { name: "Dial 4" }));

      // Only a fraction of the fresh timeout has elapsed, so no dial yet.
      act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS / 2));
      expect(onDial).not.toHaveBeenCalled();
      // Completing the fresh timeout fires the dial once.
      act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS / 2));
      expect(onDial).toHaveBeenCalledTimes(1);
      expect(onDial).toHaveBeenCalledWith(10004);
    });

    it("# sends immediately without waiting for the timeout", () => {
      const onDial = vi.fn();
      render(<DialPad onDial={onDial} interDigitMs={SHORT_INTER_DIGIT_MS} />);
      for (const d of ["1", "0", "0", "0", "5"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      fireEvent.click(screen.getByRole("button", { name: /place the call/i }));
      expect(onDial).toHaveBeenCalledTimes(1);
      expect(onDial).toHaveBeenCalledWith(10005);
      // Advancing past the timeout must not fire a duplicate dial.
      act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS * 5));
      expect(onDial).toHaveBeenCalledTimes(1);
    });
  });

  // --- Keyboard dialing (Req 7.1): the whole dial -> send flow is operable
  // from the keyboard with focus on the pad group, without tabbing to each key.

  it("exposes the pad as a focusable group", () => {
    render(<DialPad />);
    const pad = screen.getByRole("group", { name: /dial pad/i });
    // Focusable in one tab stop (keyboard users land here, then type).
    expect(pad).toHaveAttribute("tabindex", "0");
  });

  it("types digits into the display from the pad group", () => {
    render(<DialPad />);
    const pad = screen.getByRole("group", { name: /dial pad/i });
    for (const key of ["1", "0", "0", "0", "3"]) {
      fireEvent.keyDown(pad, { key });
    }
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("10003");
  });

  it("erases the last digit on Backspace and Delete", () => {
    render(<DialPad />);
    const pad = screen.getByRole("group", { name: /dial pad/i });
    for (const key of ["1", "2", "3"]) {
      fireEvent.keyDown(pad, { key });
    }
    fireEvent.keyDown(pad, { key: "Backspace" });
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("12");
    fireEvent.keyDown(pad, { key: "Delete" });
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("1");
  });

  it.each([{ sendKey: "Enter" }, { sendKey: "#" }])(
    "sends with $sendKey once five digits are typed, keeping the number visible",
    ({ sendKey }) => {
      const onDial = vi.fn();
      render(<DialPad onDial={onDial} />);
      const pad = screen.getByRole("group", { name: /dial pad/i });

      // Send on an incomplete number does nothing.
      fireEvent.keyDown(pad, { key: "1" });
      fireEvent.keyDown(pad, { key: sendKey });
      expect(onDial).not.toHaveBeenCalled();

      for (const key of ["0", "0", "0", "4"]) {
        fireEvent.keyDown(pad, { key });
      }
      fireEvent.keyDown(pad, { key: sendKey });
      expect(onDial).toHaveBeenCalledWith(10004);
      // PR-C4: the dialed number stays visible after placing the call.
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
        "10004",
      );
    },
  );

  it("ignores * typed on the keyboard", () => {
    render(<DialPad />);
    const pad = screen.getByRole("group", { name: /dial pad/i });
    for (const key of ["1", "*", "2", "*", "3"]) {
      fireEvent.keyDown(pad, { key });
    }
    expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("123");
  });

  it("ignores keyboard input when disabled and is not focusable", () => {
    const onDial = vi.fn();
    render(<DialPad onDial={onDial} disabled />);
    const pad = screen.getByRole("group", { name: /dial pad/i });
    expect(pad).toHaveAttribute("tabindex", "-1");
    for (const key of ["1", "0", "0", "0", "5", "Enter", "#"]) {
      fireEvent.keyDown(pad, { key });
    }
    expect(onDial).not.toHaveBeenCalled();
    expect(screen.getByLabelText(/dialed number/i)).not.toHaveTextContent("1");
  });

  // --- DTMF press-and-hold tone (PR-B6) -----------------------------------

  describe("DTMF press-and-hold tone", () => {
    it("starts the tone for a key on pointer down and stops on pointer up", () => {
      const dtmf = makeFakeDtmf();
      render(<DialPad dtmf={dtmf} />);
      const key = screen.getByRole("button", { name: "Dial 7" });

      fireEvent.pointerDown(key);
      expect(dtmf.starts).toEqual(["7"]);
      expect(dtmf.stops).toBe(0);

      fireEvent.pointerUp(key);
      expect(dtmf.stops).toBe(1);
    });

    it("stops the tone on pointer leave and pointer cancel", () => {
      const dtmf = makeFakeDtmf();
      render(<DialPad dtmf={dtmf} />);
      const two = screen.getByRole("button", { name: "Dial 2" });

      fireEvent.pointerDown(two);
      fireEvent.pointerLeave(two);
      expect(dtmf.stops).toBe(1);

      fireEvent.pointerDown(two);
      fireEvent.pointerCancel(two);
      expect(dtmf.stops).toBe(2);
    });

    // Mouse DTMF bug (PR-G3). A real browser (Chrome) moves focus to a button
    // on mousedown, which comes right after pointerdown. Clicking key B while
    // key A still has focus from the previous click therefore runs: pointerdown
    // on B (tone starts), then blur on A. The blur on A must not cut B's tone.
    it("keeps a mouse-held key's tone when focus moves off the previous key", () => {
      const dtmf = makeFakeDtmf();
      render(<DialPad dtmf={dtmf} />);
      const one = screen.getByRole("button", { name: "Dial 1" });
      const two = screen.getByRole("button", { name: "Dial 2" });

      // First click on 1: pointer down, focus lands on 1, pointer up, click.
      fireEvent.pointerDown(one);
      act(() => one.focus());
      fireEvent.pointerUp(one);
      fireEvent.click(one);
      expect(dtmf.starts).toEqual(["1"]);
      expect(dtmf.stops).toBe(1);

      // Second click on 2, in browser order: pointerdown, then the focus move
      // from 1 to 2 (blur on 1). The tone for 2 must still be sounding.
      fireEvent.pointerDown(two);
      act(() => two.focus());
      expect(dtmf.starts).toEqual(["1", "2"]);
      expect(dtmf.stops).toBe(1);

      // Releasing 2 stops it.
      fireEvent.pointerUp(two);
      expect(dtmf.stops).toBe(2);
    });

    it("stops the tone when the key loses focus (blur)", () => {
      const dtmf = makeFakeDtmf();
      render(<DialPad dtmf={dtmf} />);
      const five = screen.getByRole("button", { name: "Dial 5" });

      fireEvent.pointerDown(five);
      fireEvent.blur(five);
      expect(dtmf.stops).toBe(1);
    });

    it("sounds the # send key's tone while held, independent of sending", () => {
      const dtmf = makeFakeDtmf();
      const onDial = vi.fn();
      render(<DialPad dtmf={dtmf} onDial={onDial} />);
      // Stage a complete number so clicking # also sends.
      for (const d of ["1", "0", "0", "0", "6"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      const send = screen.getByRole("button", { name: /place the call/i });
      fireEvent.pointerDown(send);
      expect(dtmf.starts).toEqual(["#"]);
      // The click still sends (tone is the audio layer on top of the intent).
      fireEvent.click(send);
      expect(onDial).toHaveBeenCalledWith(10006);
      fireEvent.pointerUp(send);
      expect(dtmf.stops).toBe(1);
    });

    it("starts on keydown and stops on keyup, appending the digit once", () => {
      const dtmf = makeFakeDtmf();
      render(<DialPad dtmf={dtmf} />);
      const pad = screen.getByRole("group", { name: /dial pad/i });

      fireEvent.keyDown(pad, { key: "3" });
      expect(dtmf.starts).toEqual(["3"]);
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("3");

      fireEvent.keyUp(pad, { key: "3" });
      expect(dtmf.stops).toBe(1);
    });

    it("does not restart the tone or re-append on keyboard auto-repeat", () => {
      const dtmf = makeFakeDtmf();
      render(<DialPad dtmf={dtmf} />);
      const pad = screen.getByRole("group", { name: /dial pad/i });

      // Browsers fire repeated keydown while a key is physically held, with
      // `repeat: true` on every synthetic repeat after the initial press.
      fireEvent.keyDown(pad, { key: "8" });
      fireEvent.keyDown(pad, { key: "8", repeat: true });
      fireEvent.keyDown(pad, { key: "8", repeat: true });

      // Tone started once, digit appended once — not per repeat.
      expect(dtmf.starts).toEqual(["8"]);
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("8");
      expect(screen.getByLabelText(/dialed number/i)).not.toHaveTextContent(
        "88",
      );

      fireEvent.keyUp(pad, { key: "8" });
      expect(dtmf.stops).toBe(1);
    });

    it("plays no tone when the pad is disabled (on-hook)", () => {
      const dtmf = makeFakeDtmf();
      render(<DialPad dtmf={dtmf} disabled />);
      const pad = screen.getByRole("group", { name: /dial pad/i });

      // Keyboard path is guarded by disabled.
      fireEvent.keyDown(pad, { key: "1" });
      // The digit buttons are disabled, so pointer events never reach them.
      expect(dtmf.starts).toEqual([]);
      expect(dtmf.stops).toBe(0);
    });

    it("stops a held tone when the pad becomes disabled", () => {
      const dtmf = makeFakeDtmf();
      const { rerender } = render(<DialPad dtmf={dtmf} />);
      fireEvent.pointerDown(screen.getByRole("button", { name: "Dial 9" }));
      expect(dtmf.starts).toEqual(["9"]);

      // Going on-hook mid-hold must release the tone so it can't stick on.
      rerender(<DialPad dtmf={dtmf} disabled />);
      expect(dtmf.stops).toBe(1);
    });

    it("stops a held tone on unmount", () => {
      const dtmf = makeFakeDtmf();
      const { unmount } = render(<DialPad dtmf={dtmf} />);
      fireEvent.pointerDown(screen.getByRole("button", { name: "Dial 4" }));
      expect(dtmf.starts).toEqual(["4"]);

      unmount();
      expect(dtmf.stops).toBe(1);
    });
  });

  // --- Persistent dialed-number display (PR-C4) ---------------------------
  //
  // After placing a call the readout keeps showing the dialed number (it does
  // NOT reset to the "-----" placeholder) through Dialing/Ringing/Active/Busy.
  // It clears when the line returns to Idle (hangup / call end) or when the
  // member begins a new number (re-dial clears the stale one first).

  describe("persistent dialed-number display (PR-C4)", () => {
    // All three ways to place the call keep the dialed number visible.
    it.each<{
      name: string;
      send: () => void;
      usesTimers: boolean;
    }>([
      {
        name: "Call button",
        usesTimers: false,
        send: () => {
          fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
        },
      },
      {
        name: "# send key",
        usesTimers: false,
        send: () => {
          fireEvent.click(
            screen.getByRole("button", { name: /place the call/i }),
          );
        },
      },
      {
        name: "inter-digit auto-dial",
        usesTimers: true,
        send: () => {
          act(() => vi.advanceTimersByTime(SHORT_INTER_DIGIT_MS));
        },
      },
    ])(
      "keeps the dialed number visible after placing via the $name",
      ({ send, usesTimers }) => {
        if (usesTimers) {
          vi.useFakeTimers();
        }
        try {
          const onDial = vi.fn();
          render(
            <DialPad onDial={onDial} interDigitMs={SHORT_INTER_DIGIT_MS} />,
          );
          for (const d of ["1", "0", "0", "0", "9"]) {
            fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
          }
          send();
          expect(onDial).toHaveBeenCalledWith(10009);
          // The number remains in the readout rather than resetting.
          expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
            "10009",
          );
        } finally {
          if (usesTimers) {
            vi.runOnlyPendingTimers();
            vi.useRealTimers();
          }
        }
      },
    );

    it("keeps the number visible across Dialing/Ringing/Active/Busy", () => {
      const onDial = vi.fn();
      const { rerender } = render(<DialPad onDial={onDial} callState="Idle" />);
      for (const d of ["1", "0", "0", "1", "0"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
      expect(onDial).toHaveBeenCalledWith(10010);

      // The line progresses through the active phases; the readout holds.
      for (const state of ["Dialing", "Ringing", "Active", "Busy"] as const) {
        rerender(<DialPad onDial={onDial} callState={state} />);
        expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
          "10010",
        );
      }
    });

    it("clears the display to the placeholder when the line returns to Idle (hangup)", () => {
      const onDial = vi.fn();
      const { rerender } = render(<DialPad onDial={onDial} callState="Idle" />);
      for (const d of ["1", "0", "0", "1", "1"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
      // Active call: number is showing.
      rerender(<DialPad onDial={onDial} callState="Active" />);
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
        "10011",
      );

      // Hang up — the line returns to Idle and the readout clears to the
      // five-slot "-----" placeholder.
      rerender(<DialPad onDial={onDial} callState="Idle" />);
      const display = screen.getByLabelText(/dialed number/i);
      expect(display).not.toHaveTextContent("10011");
      expect(display).toHaveTextContent("\u2013\u2013\u2013\u2013\u2013");
    });

    it("clears the stale number when a fresh digit starts a new entry (re-dial)", () => {
      const onDial = vi.fn();
      render(<DialPad onDial={onDial} />);
      for (const d of ["1", "0", "0", "1", "2"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent(
        "10012",
      );

      // Starting a new number clears the placed one first — the fresh digit
      // does NOT append to "10012".
      fireEvent.click(screen.getByRole("button", { name: "Dial 2" }));
      const display = screen.getByLabelText(/dialed number/i);
      expect(display).not.toHaveTextContent("10012");
      expect(display).toHaveTextContent("2");

      // The rest of a fresh, complete number dials cleanly.
      for (const d of ["0", "0", "1", "3"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      fireEvent.click(screen.getByRole("button", { name: /^call$/i }));
      expect(onDial).toHaveBeenLastCalledWith(20013);
    });

    it("does not clear a fresh at-Idle entry the member is still typing", () => {
      // Re-rendering while still at Idle (no transition into Idle) must not
      // wipe digits being entered before any call is placed.
      const { rerender } = render(<DialPad callState="Idle" />);
      for (const d of ["1", "0", "0"]) {
        fireEvent.click(screen.getByRole("button", { name: `Dial ${d}` }));
      }
      rerender(<DialPad callState="Idle" />);
      expect(screen.getByLabelText(/dialed number/i)).toHaveTextContent("100");
    });
  });
});
