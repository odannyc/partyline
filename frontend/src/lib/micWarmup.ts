/**
 * Microphone pre-warm for the Party Line handset.
 *
 * PR-B3 wants the browser to request microphone permission UP FRONT, the moment
 * a member enters the home (the home screen mounts), so the mic is already
 * granted and warm before any call connects. That way a pickup publishes audio
 * instantly and prompt-free rather than stalling the first call on a permission
 * dialog.
 *
 * This helper asks for the mic exactly once and then immediately stops the
 * obtained tracks: we only want the PERMISSION primed, not a held stream.
 * LiveKit acquires its own microphone track on JOIN_ROOM, so holding a stream
 * here would needlessly keep the mic (and its indicator light) on while the
 * line is idle.
 *
 * Two hard requirements shape the contract:
 *   - It is a NO-OP where there is no media layer (jsdom / tests / insecure
 *     contexts that don't expose `navigator.mediaDevices`), so importing it
 *     never throws and tests can run without a WebRTC stack.
 *   - A rejection (the member denies, or no device exists) is SWALLOWED and
 *     non-fatal: signaling and the UI keep working, and the call still connects
 *     later — just without outgoing audio until permission is granted. The
 *     returned promise therefore always resolves; it never rejects.
 */

/** Primes microphone permission by requesting an audio stream and immediately
 * stopping the tracks it returns. Resolves once the attempt settles (granted,
 * denied, or unavailable); it never rejects, so callers can fire it on mount
 * without a catch and without risk of an unhandled rejection. */
export type MicWarmup = () => Promise<void>;

/**
 * The default pre-warm: request `{ audio: true }` via `getUserMedia`, then stop
 * every track so only the permission grant remains. Guards for environments
 * with no `navigator.mediaDevices` (jsdom, non-secure contexts) by returning
 * immediately, and swallows any rejection so a denial never surfaces as an
 * error to the caller.
 */
export const warmUpMicrophone: MicWarmup = async () => {
  const media =
    typeof navigator !== "undefined" ? navigator.mediaDevices : undefined;
  // No media layer (jsdom / tests / insecure context): nothing to prime.
  if (!media || typeof media.getUserMedia !== "function") {
    return;
  }
  try {
    const stream = await media.getUserMedia({ audio: true });
    // We only wanted the permission primed, not a held stream — LiveKit will
    // acquire its own track on JOIN_ROOM. Release the tracks right away so the
    // mic/indicator doesn't stay on while the line is idle.
    for (const track of stream.getTracks()) {
      track.stop();
    }
  } catch {
    // Denied / no device / blocked: non-fatal. Signaling and the UI keep
    // working; the call still connects later, just without outgoing audio until
    // the member grants the mic. Deliberately swallowed.
  }
};
