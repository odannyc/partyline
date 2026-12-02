import { useCallback, useSyncExternalStore } from "react";

/** True when this environment can evaluate media queries (jsdom cannot). */
function canMatch(): boolean {
  return (
    typeof window !== "undefined" && typeof window.matchMedia === "function"
  );
}

/**
 * useMediaQuery reports whether a CSS media query matches, and re-renders when
 * that changes (a window resize across the breakpoint). Where matchMedia is
 * unavailable (jsdom, very old browsers) it returns the fallback.
 */
export function useMediaQuery(query: string, fallback: boolean): boolean {
  const subscribe = useCallback(
    (onChange: () => void) => {
      if (!canMatch()) {
        return () => undefined;
      }
      const mql = window.matchMedia(query);
      if (typeof mql.addEventListener === "function") {
        mql.addEventListener("change", onChange);
        return () => mql.removeEventListener("change", onChange);
      }
      // Older Safari only has the deprecated listener API.
      mql.addListener(onChange);
      return () => mql.removeListener(onChange);
    },
    [query],
  );
  const getSnapshot = () =>
    canMatch() ? window.matchMedia(query).matches : fallback;
  return useSyncExternalStore(subscribe, getSnapshot, () => fallback);
}
