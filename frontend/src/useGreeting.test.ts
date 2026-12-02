import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import * as api from "./lib/api";
import { ApiError, type StoredGreeting } from "./lib/api";
import { useGreeting } from "./useGreeting";

const HOME = 10001;

function stored(over: Partial<StoredGreeting> = {}): StoredGreeting {
  return {
    audio: new Blob(["clip"], { type: "audio/webm" }),
    recordedAt: "2026-10-31T21:41:00.000Z",
    ...over,
  };
}

describe("useGreeting (PR-H1)", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each([
    { name: "a custom greeting", loaded: stored() },
    { name: "the default greeting", loaded: null },
  ])("loads $name on mount", async ({ loaded }) => {
    const fetch = vi.spyOn(api, "fetchGreeting").mockResolvedValue(loaded);
    const { result } = renderHook(() => useGreeting(HOME));

    expect(result.current.greeting).toBeUndefined();
    await waitFor(() => expect(result.current.greeting).toEqual(loaded));
    expect(fetch).toHaveBeenCalledWith(HOME);
    expect(result.current.error).toBeNull();
  });

  it("surfaces a load failure", async () => {
    vi.spyOn(api, "fetchGreeting").mockRejectedValue(
      new ApiError(500, "could not load greeting"),
    );
    const { result } = renderHook(() => useGreeting(HOME));
    await waitFor(() =>
      expect(result.current.error).toBe("could not load greeting"),
    );
    expect(result.current.greeting).toBeUndefined();
  });

  it("drops a stale response after the home changes", async () => {
    let resolveFirst: (g: StoredGreeting | null) => void = () => undefined;
    vi.spyOn(api, "fetchGreeting")
      .mockImplementationOnce(
        () => new Promise((resolve) => (resolveFirst = resolve)),
      )
      .mockResolvedValueOnce(null);
    const { result, rerender } = renderHook(({ home }) => useGreeting(home), {
      initialProps: { home: HOME },
    });

    rerender({ home: 10002 });
    await waitFor(() => expect(result.current.greeting).toBeNull());
    await act(async () => resolveFirst(stored()));
    expect(result.current.greeting).toBeNull();
  });

  it("resets to the default and re-loads", async () => {
    vi.spyOn(api, "fetchGreeting")
      .mockResolvedValueOnce(stored())
      .mockResolvedValueOnce(null);
    const del = vi.spyOn(api, "deleteGreeting").mockResolvedValue();
    const { result } = renderHook(() => useGreeting(HOME));
    await waitFor(() => expect(result.current.greeting).not.toBeUndefined());

    await act(() => result.current.resetToDefault());

    expect(del).toHaveBeenCalledWith(HOME);
    expect(result.current.greeting).toBeNull();
    expect(result.current.resetting).toBe(false);
  });

  it("keeps the custom greeting when the reset fails", async () => {
    vi.spyOn(api, "fetchGreeting").mockResolvedValue(stored());
    vi.spyOn(api, "deleteGreeting").mockRejectedValue(
      new ApiError(500, "could not reset greeting"),
    );
    const { result } = renderHook(() => useGreeting(HOME));
    await waitFor(() => expect(result.current.greeting).not.toBeUndefined());

    await act(() => result.current.resetToDefault());

    expect(result.current.error).toBe("could not reset greeting");
    expect(result.current.greeting).toEqual(stored());
  });
});
