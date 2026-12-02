import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useMediaQuery } from "./useMediaQuery";

describe("useMediaQuery (PR-H5)", () => {
  const realMatchMedia = window.matchMedia;

  afterEach(() => {
    window.matchMedia = realMatchMedia;
  });

  /** A controllable matchMedia: `set` flips the match and fires "change". */
  function installMatchMedia(initial: boolean) {
    let matches = initial;
    const listeners = new Set<() => void>();
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      get matches() {
        return matches;
      },
      media: query,
      addEventListener: (_: string, fn: () => void) => listeners.add(fn),
      removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    }));
    return {
      set(next: boolean) {
        matches = next;
        listeners.forEach((fn) => fn());
      },
      listeners,
    };
  }

  it.each([true, false])(
    "returns the fallback (%s) where matchMedia is unavailable",
    (fallback) => {
      // jsdom has no matchMedia.
      window.matchMedia = undefined as unknown as typeof window.matchMedia;
      const { result } = renderHook(() =>
        useMediaQuery("(min-width: 48rem)", fallback),
      );
      expect(result.current).toBe(fallback);
    },
  );

  it("follows the query as it changes and unsubscribes on unmount", () => {
    const mq = installMatchMedia(false);
    const { result, unmount } = renderHook(() =>
      useMediaQuery("(min-width: 48rem)", true),
    );
    expect(result.current).toBe(false);

    act(() => mq.set(true));
    expect(result.current).toBe(true);

    unmount();
    expect(mq.listeners.size).toBe(0);
  });
});
