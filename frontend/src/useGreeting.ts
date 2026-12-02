import { useCallback, useEffect, useRef, useState } from "react";
import {
  ApiError,
  deleteGreeting,
  fetchGreeting,
  type StoredGreeting,
} from "./lib/api";

/** What useGreeting returns for the answering machine's greeting section. */
export interface GreetingControls {
  /** The home's current greeting: undefined until the first load finishes,
   * null when the home uses the default greeting, or the custom greeting. */
  greeting: StoredGreeting | null | undefined;
  /** The last load or reset failure, cleared by the next success. */
  error: string | null;
  /** True while a switch back to the default greeting is in flight. */
  resetting: boolean;
  /** Re-load the greeting from the server (after a save). The current value
   * stays on screen while it loads. */
  reload: () => Promise<void>;
  /** Remove the custom greeting so callers hear the default, then re-load. */
  resetToDefault: () => Promise<void>;
}

/**
 * useGreeting loads a home's outgoing greeting from the server on mount and
 * whenever the home changes (PR-H1), so the machine shows the same greeting
 * after a refresh and for every member of the home. A response that arrives
 * after a newer request was started is dropped, so a slow load can never
 * overwrite a fresher one.
 */
export function useGreeting(homeNumber: number): GreetingControls {
  const [greeting, setGreeting] = useState<StoredGreeting | null | undefined>(
    undefined,
  );
  const [error, setError] = useState<string | null>(null);
  const [resetting, setResetting] = useState(false);
  const requestRef = useRef(0);

  const reload = useCallback(async () => {
    const request = ++requestRef.current;
    try {
      const loaded = await fetchGreeting(homeNumber);
      if (request === requestRef.current) {
        setGreeting(loaded);
        setError(null);
      }
    } catch (err) {
      if (request === requestRef.current) {
        setError(
          err instanceof ApiError ? err.message : "could not load the greeting",
        );
      }
    }
  }, [homeNumber]);

  useEffect(() => {
    const requests = requestRef;
    setGreeting(undefined);
    setError(null);
    void reload();
    return () => {
      // Drop any response still in flight for the previous home.
      requests.current++;
    };
  }, [reload]);

  const resetToDefault = useCallback(async () => {
    setResetting(true);
    setError(null);
    try {
      await deleteGreeting(homeNumber);
      await reload();
    } catch (err) {
      setError(
        err instanceof ApiError ? err.message : "could not reset the greeting",
      );
    } finally {
      setResetting(false);
    }
  }, [homeNumber, reload]);

  return { greeting, error, resetting, reload, resetToDefault };
}
