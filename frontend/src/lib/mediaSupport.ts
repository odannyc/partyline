/**
 * Microphone availability for the current page (PR-E3).
 *
 * Browsers only expose `navigator.mediaDevices` on secure origins (HTTPS or
 * `localhost`). A laptop opening the app at the host's LAN address over plain
 * HTTP (e.g. `http://192.168.1.55:5173`) has no mic at all, so the mic warm-up
 * silently no-ops and LiveKit cannot publish audio. This helper names that case
 * so the home screen can warn instead of failing silently.
 */

/** Whether this page can capture the microphone:
 * - "ok": secure context with getUserMedia available.
 * - "insecure-origin": the page is not a secure context (plain HTTP on a
 *   non-localhost address), so the browser hides the mic.
 * - "unsupported": secure context, but the browser has no getUserMedia. */
export type MicAvailability = "ok" | "insecure-origin" | "unsupported";

/** The browser facts micAvailability decides from. Injectable so tests drive
 * every case without touching globals. */
export interface MediaEnv {
  isSecureContext: boolean;
  hasGetUserMedia: boolean;
}

/** Reads the real browser facts. Tolerates a missing window/navigator (SSR or
 * a bare test environment) by reporting them as absent. */
export function browserMediaEnv(): MediaEnv {
  const secure = typeof window !== "undefined" && window.isSecureContext;
  const media =
    typeof navigator !== "undefined" ? navigator.mediaDevices : undefined;
  return {
    isSecureContext: secure === true,
    hasGetUserMedia: typeof media?.getUserMedia === "function",
  };
}

/** Classifies microphone availability. An insecure origin takes precedence:
 * browsers withhold mediaDevices there, so "no getUserMedia" on an insecure
 * page is the origin's fault, not the browser's. */
export function micAvailability(
  env: MediaEnv = browserMediaEnv(),
): MicAvailability {
  if (!env.isSecureContext) {
    return "insecure-origin";
  }
  if (!env.hasGetUserMedia) {
    return "unsupported";
  }
  return "ok";
}
