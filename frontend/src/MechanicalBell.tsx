import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useRef,
  useState,
} from "react";
import {
  BELL_RING_SECONDS,
  BELL_SILENCE_SECONDS,
  createOneShotSoundPlayer,
} from "./lib/transitionSounds";

/** One full ring cycle in ms: a 2s burst of clapper strikes, then 4s silent
 * (PR-G4). Each `play()` synthesizes one whole burst. */
const RING_CYCLE_MS = (BELL_RING_SECONDS + BELL_SILENCE_SECONDS) * 1000;

/**
 * Imperative handle exposed by the MechanicalBell. The RING wiring (task 4.3)
 * will call `ring()` when the backend fans out a RING over the WebSocket, and
 * `stop()` when the caller hangs up during ring (Requirement 12.3). Keeping the
 * trigger imperative lets the call-signaling layer drive the bell without this
 * component owning any call state.
 */
export interface MechanicalBellHandle {
  /** Start ringing: animate the bell and play the mechanical bell sound. */
  ring: () => void;
  /** Stop ringing immediately (caller hung up, or the call was answered). */
  stop: () => void;
}

interface MechanicalBellProps {
  /**
   * Optional sound player. Defaults to the shared sound engine's one-shot,
   * eerie-tinged RING clang (Web Audio synthesis — no asset) so the component
   * is self-contained. Injectable so tests can assert the bell fires without
   * touching real audio.
   */
  playSound?: () => void;
}

// A single shared one-shot RING player for the component. It synthesizes one
// 2s ring burst per call; the component owns the 2s on / 4s off cadence. No-op
// when Web Audio is unavailable (jsdom) so the bell still animates and tests
// stay silent.
const ringOnce = createOneShotSoundPlayer();

/**
 * Skeuomorphic twin-gong mechanical bell. On `ring()` it shakes the clapper and
 * plays the Web-Audio-synthesized electromechanical ring burst, repeating every
 * 6s (2s ringing, 4s silent) until `stop()`. The RING signaling that drives it
 * is wired from HomeScreen.
 *
 * Validates: Requirement 7.2 (play a mechanical bell sound on incoming ring).
 */
export const MechanicalBell = forwardRef<
  MechanicalBellHandle,
  MechanicalBellProps
>(function MechanicalBell({ playSound }, ref) {
  const [ringing, setRinging] = useState(false);
  // Repeats the clang on a cadence while ringing; cleared on stop/unmount.
  const loopRef = useRef<ReturnType<typeof setInterval> | null>(null);

  const play = useCallback(() => {
    if (playSound) {
      playSound();
      return;
    }
    ringOnce("RING");
  }, [playSound]);

  const stop = useCallback(() => {
    if (loopRef.current !== null) {
      clearInterval(loopRef.current);
      loopRef.current = null;
    }
    setRinging(false);
  }, []);

  const ring = useCallback(() => {
    setRinging(true);
    play();
    if (loopRef.current === null) {
      // Standard landline cadence: a 2s ring burst every 6s (PR-G4).
      loopRef.current = setInterval(play, RING_CYCLE_MS);
    }
  }, [play]);

  useImperativeHandle(ref, () => ({ ring, stop }), [ring, stop]);

  // Never leave a timer running past unmount.
  useEffect(() => stop, [stop]);

  return (
    <div
      className={`mechanical-bell${ringing ? " mechanical-bell--ringing" : ""}`}
      role="img"
      aria-label={ringing ? "Phone is ringing" : "Phone bell"}
      aria-live="polite"
      data-ringing={ringing}
    >
      <span className="mechanical-bell__gong" aria-hidden="true" />
      <span className="mechanical-bell__clapper" aria-hidden="true" />
      <span className="mechanical-bell__gong" aria-hidden="true" />
    </div>
  );
});
