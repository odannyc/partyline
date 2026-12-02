import { createRef } from "react";
import { act, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MechanicalBell, type MechanicalBellHandle } from "./MechanicalBell";

describe("MechanicalBell", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.runOnlyPendingTimers();
    vi.useRealTimers();
  });

  it("is silent until it is told to ring", () => {
    const playSound = vi.fn();
    render(<MechanicalBell playSound={playSound} />);
    expect(screen.getByRole("img")).toHaveAttribute("data-ringing", "false");
    expect(playSound).not.toHaveBeenCalled();
  });

  it("plays the bell sound and marks ringing on ring()", () => {
    const playSound = vi.fn();
    const ref = createRef<MechanicalBellHandle>();
    render(<MechanicalBell ref={ref} playSound={playSound} />);

    act(() => ref.current!.ring());

    expect(playSound).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("img")).toHaveAttribute("data-ringing", "true");
    expect(screen.getByRole("img")).toHaveAccessibleName(/ringing/i);
  });

  it("repeats the ring burst every 6s (2s ringing, 4s silent)", () => {
    const playSound = vi.fn();
    const ref = createRef<MechanicalBellHandle>();
    render(<MechanicalBell ref={ref} playSound={playSound} />);

    act(() => ref.current!.ring());
    expect(playSound).toHaveBeenCalledTimes(1);

    // Nothing new during the rest of the first cycle.
    act(() => vi.advanceTimersByTime(5999));
    expect(playSound).toHaveBeenCalledTimes(1);

    // The next burst starts at 6s, and the one after at 12s.
    act(() => vi.advanceTimersByTime(1));
    expect(playSound).toHaveBeenCalledTimes(2);
    act(() => vi.advanceTimersByTime(6000));
    expect(playSound).toHaveBeenCalledTimes(3);
  });

  it("stops ringing and halts the cadence on stop()", () => {
    const playSound = vi.fn();
    const ref = createRef<MechanicalBellHandle>();
    render(<MechanicalBell ref={ref} playSound={playSound} />);

    act(() => ref.current!.ring());
    act(() => ref.current!.stop());
    const callsAtStop = playSound.mock.calls.length;
    act(() => vi.advanceTimersByTime(3000));

    expect(screen.getByRole("img")).toHaveAttribute("data-ringing", "false");
    // No further clangs after stop.
    expect(playSound.mock.calls.length).toBe(callsAtStop);
  });
});
