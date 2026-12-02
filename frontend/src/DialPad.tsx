import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { dialKeyAction } from "./lib/dialKeys";
import type { CallStateValue } from "./lib/wsMessages";
import {
  createDtmfPlayer,
  type DtmfKey,
  type DtmfPlayer,
} from "./lib/transitionSounds";

/** A 5-digit Home Number is the shortest dialable target (≥ 10000). */
const HOME_NUMBER_LENGTH = 5;

/** The twelve-key landline layout, rows of three. */
const KEYPAD_ROWS = [
  ["1", "2", "3"],
  ["4", "5", "6"],
  ["7", "8", "9"],
  ["*", "0", "#"],
] as const;

/** The letters printed under each digit on a 2554 Touch-Tone key (PR-G1).
 * Rendered by CSS from a data attribute, so they are decoration only and never
 * part of the key's text or accessible name. */
const KEY_LETTERS: Readonly<Record<string, string>> = {
  "2": "ABC",
  "3": "DEF",
  "4": "GHI",
  "5": "JKL",
  "6": "MNO",
  "7": "PRS",
  "8": "TUV",
  "9": "WXY",
  "0": "OPER",
};

/** The set of keys that produce a DTMF tone (all twelve keypad keys). Used to
 * classify a keyboard key as DTMF-able before starting a held tone. */
const DTMF_KEYS: ReadonlySet<string> = new Set(KEYPAD_ROWS.flat());

/** Default inter-digit timeout (ms): how long the pad waits after a complete
 * Home Number before auto-placing the call, emulating a landline. */
const DEFAULT_INTER_DIGIT_MS = 3000;

/**
 * Imperative controls the handset uses on the hook switch (PR-G3). Lifting the
 * receiver with a complete number dials it; hanging up clears the readout even
 * when no call was placed.
 */
export interface DialPadHandle {
  /** Place the call for the staged number, as if Call were pressed. Returns
   * true when a call was placed, false when the entry is incomplete, already
   * placed, or the pad is disabled. */
  dialIfComplete: () => boolean;
  /** Empty the readout and drop the placed-number flag. */
  clear: () => void;
}

interface DialPadProps {
  /**
   * Called with the full 5-digit number when a dial is committed — either the
   * inter-digit timeout elapsing on a complete number or the `#` "send" key.
   * Optional so the pad renders standalone.
   */
  onDial?: (homeNumber: number) => void;
  /** Disables entry and dialing. The pad accepts digits ONLY when enabled; the
   * handset enables it only while the shared line is Idle, on-hook or off-hook
   * (PR-C2), and disables it on any non-Idle state (Dialing/Ringing/Active/
   * Busy) per the shared-line lockout (PR-D1). */
  disabled?: boolean;
  /**
   * Inter-digit timeout in milliseconds. Once a complete Home Number has been
   * entered and the member pauses this long, the call is auto-placed; any
   * further digit resets the timer. Injectable so tests drive it with a short
   * value / fake timers. Defaults to ~3s like a real landline.
   */
  interDigitMs?: number;
  /**
   * The press-and-hold DTMF tone player (PR-B6). Each keypad key sounds its own
   * steady touch-tone pitch while held, stopping on release. Injectable so
   * tests assert start/stop without real audio; defaults to the Web Audio
   * player, which is a safe no-op when Web Audio is unavailable.
   */
  dtmf?: DtmfPlayer;
  /**
   * The line's current call state (PR-C4). The pad keeps the dialed number
   * visible after placing the call and clears the display when the line
   * returns to Idle (hangup / call end). Threaded from the handset; defaults to
   * Idle so a bare pad behaves like a fresh, un-dialed line.
   */
  callState?: CallStateValue;
}

/**
 * Skeuomorphic dial pad for entering a 5-digit Home Number, behaving like an
 * old landline. Digits accumulate up to five places; `*` is inert and `#` acts
 * as the "send" key. An explicit "Call" button places the call (PR-C3); the
 * `#` key and the inter-digit auto-dial remain as additional ways to send
 * (PR-B4). A "Clear" button beside Call erases the whole entry (PR-G3);
 * Backspace or Delete on the keyboard erases the last digit.
 *
 * On-hook dialing (PR-C2): the pad accepts input whenever `disabled` is false,
 * which the handset drives from `canDial(callState)` alone — the receiver may
 * be on-hook or off-hook. Placing the call lifts the receiver as part of
 * connecting.
 *
 * Auto-dial: once five digits are entered, an inter-digit timer (`interDigitMs`,
 * ~3s by default, injectable for tests) starts; when it elapses the call is
 * placed automatically. Any further digit resets it. Pressing `#` places the
 * call immediately, bypassing the timeout (no-op if the number is incomplete).
 *
 * Keyboard dialing is fully operable without a mouse (Req 7.1): the keydown
 * handler lives on the pad's root (which is focusable via `tabIndex={0}`), so a
 * keyboard user can land on the pad once and type the whole number, press
 * Backspace to erase, and Enter or `#` to send — without tabbing to each
 * individual key. The on-screen digit keys and `#` stay clickable and labeled,
 * and the display announces the dialed number as it changes via its polite live
 * region.
 *
 * DTMF (PR-B6): pressing and HOLDING any key plays a continuous touch-tone at
 * that key's pitch for as long as it is held, stopping on release. The tone is
 * the AUDIO layer on top of the dial INTENT — pressing a key both sounds its
 * tone and performs its action (append digit, or `#` sends). Pointer events
 * cover mouse + touch uniformly (down starts, up/leave/cancel/blur stop), and
 * the keyboard starts on keydown / stops on keyup. Browsers fire repeated
 * keydown while a key is held, so the tone is guarded to start once per
 * physical press and the digit is appended once (on the keydown that is not an
 * auto-repeat) — holding a key does NOT re-append the digit or restart the
 * tone, which keeps dialing sane. The tone is only produced while the pad is
 * enabled, and it is always torn down on release, on disable, and on unmount so
 * a held tone can never get stuck on.
 *
 * Persistent display (PR-C4): placing the call does NOT wipe the readout.
 * After dialing (Call button, `#`, or inter-digit auto-dial) the dialed number
 * stays visible so the member can see who they dialed, persisting through
 * Dialing/Ringing/Active/Busy. The display clears back to the "-----"
 * placeholder when the line returns to Idle (hangup / call end), or the moment
 * the member starts entering a NEW number — a fresh digit after a placed call
 * clears the stale number first so a re-dial never appends to it.
 *
 * Hook switch (PR-G3): the ref exposes `dialIfComplete()` (lifting the receiver
 * with a complete number places the call) and `clear()` (hanging up always
 * clears the readout).
 *
 * Validates: Requirement 7.1 (dial pad, keyboard operable), PR-C2 (dialing
 * allowed on-hook or off-hook), PR-C3 ("Call" button places the call, with
 * `#`-sends and inter-digit auto-dial as additional triggers), PR-C4 (dialed
 * number stays visible after placing the call), PR-B6 (per-key DTMF tone
 * sustained while held), and PR-G3 (Clear button, mouse DTMF, lift to dial,
 * hang up clears).
 */
export const DialPad = forwardRef<DialPadHandle, DialPadProps>(function DialPad(
  {
    onDial,
    disabled = false,
    interDigitMs = DEFAULT_INTER_DIGIT_MS,
    dtmf,
    callState = "Idle",
  },
  ref,
) {
  const [entry, setEntry] = useState("");

  // Whether the current `entry` is a number that has already been dialed
  // (PR-C4). When true, the readout is showing a PLACED number, not a staged
  // one: it stays visible until the line returns to Idle or the member starts a
  // new number. The next fresh digit clears the stale number first (re-dial),
  // so a new entry never appends to the one just dialed.
  const [committed, setCommitted] = useState(false);

  // The DTMF player is stable for the component's lifetime. Created lazily from
  // the injected player (tests) or the real Web Audio player (browser). Held in
  // a ref so effects/handlers share the one instance without re-creating it.
  const dtmfRef = useRef<DtmfPlayer | null>(null);
  if (dtmfRef.current === null) {
    dtmfRef.current = dtmf ?? createDtmfPlayer();
  }

  // Which key's tone is currently held (null when silent). Guards the keyboard
  // auto-repeat: a repeated keydown for the already-held key is ignored, so the
  // tone starts once per physical press and the digit is appended once.
  const heldKeyRef = useRef<string | null>(null);

  // Start a held DTMF tone for `key` (no-op when disabled or already holding
  // that key). Returns whether this is a fresh press (used by the keyboard path
  // to append the digit exactly once per physical press).
  const startTone = useCallback(
    (key: string): boolean => {
      if (disabled || !DTMF_KEYS.has(key)) {
        return false;
      }
      if (heldKeyRef.current === key) {
        return false; // Auto-repeat / re-entry: already holding this tone.
      }
      heldKeyRef.current = key;
      dtmfRef.current?.start(key as DtmfKey);
      return true;
    },
    [disabled],
  );

  // Stop whatever tone is currently held. Idempotent and always safe — used on
  // pointer up/leave/cancel/blur, keyup, disable, and unmount so the tone can
  // never get stuck on.
  const stopTone = useCallback(() => {
    if (heldKeyRef.current === null) {
      return;
    }
    heldKeyRef.current = null;
    dtmfRef.current?.stop();
  }, []);

  // Stop the tone only if `key` is the one being held. Used for a key's blur:
  // in a browser, mousedown moves focus to the pressed button right AFTER
  // pointerdown started its tone, so the PREVIOUS key's blur arrives while the
  // new key is held. Stopping unconditionally there cut every mouse-pressed
  // tone off within milliseconds (PR-G3 mouse DTMF bug).
  const stopToneFor = useCallback(
    (key: string) => {
      if (heldKeyRef.current === key) {
        stopTone();
      }
    },
    [stopTone],
  );

  // The pending inter-digit auto-dial timer. Held in a ref so pressing another
  // digit, dialing, going on-hook (disabled), or unmounting can clear it.
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  const dial = useCallback(() => {
    if (disabled || entry.length !== HOME_NUMBER_LENGTH) {
      return;
    }
    clearTimer();
    onDial?.(Number(entry));
    // PR-C4: keep the dialed number visible — do NOT reset the readout. Mark it
    // committed so the next fresh digit starts a new number (re-dial) and the
    // line returning to Idle can clear it.
    setCommitted(true);
  }, [disabled, entry, onDial, clearTimer]);

  // Inter-digit auto-dial: whenever a complete number is staged and the pad is
  // enabled, arm a timer that places the call after the member pauses. The
  // effect re-runs on every entry change, so each new digit cancels the prior
  // timer and (if still complete) re-arms it — a real landline's inter-digit
  // behavior. Going on-hook (disabled) or unmounting clears it via cleanup.
  useEffect(() => {
    // Don't re-arm once the number has been placed (PR-C4): a committed number
    // stays visible without auto-dialing itself again.
    if (disabled || committed || entry.length !== HOME_NUMBER_LENGTH) {
      return;
    }
    timerRef.current = setTimeout(() => {
      timerRef.current = null;
      onDial?.(Number(entry));
      // PR-C4: keep the auto-dialed number visible, same as an explicit dial.
      setCommitted(true);
    }, interDigitMs);
    return () => clearTimer();
  }, [disabled, committed, entry, interDigitMs, onDial, clearTimer]);

  const pressDigit = useCallback(
    (key: string) => {
      if (disabled) {
        return;
      }
      // Only 0-9 build a Home Number; * and # are not digits.
      if (key < "0" || key > "9") {
        return;
      }
      // Re-dial (PR-C4): a fresh digit after a placed number starts a NEW
      // entry. Clear the committed number so the new digit doesn't append to
      // the stale one, and drop the committed flag.
      if (committed) {
        setCommitted(false);
        setEntry(key);
        return;
      }
      setEntry((prev) =>
        prev.length >= HOME_NUMBER_LENGTH ? prev : prev + key,
      );
    },
    [disabled, committed],
  );

  const backspace = useCallback(() => {
    if (disabled) {
      return;
    }
    // Erasing after a placed number also begins a new entry (PR-C4): drop the
    // committed flag so the readout reflects live editing again.
    if (committed) {
      setCommitted(false);
      setEntry("");
      return;
    }
    setEntry((prev) => prev.slice(0, -1));
  }, [disabled, committed]);

  // Erase the whole entry (Clear button, hang up). Clearing the entry also
  // cancels a pending auto-dial, since the timer effect re-runs on the change.
  const clear = useCallback(() => {
    setEntry("");
    setCommitted(false);
  }, []);

  useImperativeHandle(
    ref,
    () => ({
      dialIfComplete: () => {
        if (disabled || committed || entry.length !== HOME_NUMBER_LENGTH) {
          return false;
        }
        dial();
        return true;
      },
      clear,
    }),
    [disabled, committed, entry, dial, clear],
  );

  // The tone must never outlive the pad being usable: stop it when the pad is
  // disabled (going on-hook) and when the component unmounts.
  useEffect(() => {
    if (disabled) {
      stopTone();
    }
    return () => stopTone();
  }, [disabled, stopTone]);

  // PR-C4: clear the dialed number when the line RETURNS to Idle — a hangup or
  // the call otherwise ending. The number stays visible while the line is off
  // Idle (Dialing/Ringing/Active/Busy); the moment it drops back to Idle the
  // readout resets to the "-----" placeholder, ready for a fresh number. We
  // fire on the transition INTO Idle (not on every render) so a fresh at-Idle
  // entry — the normal pre-dial state — is never wiped out from under the
  // member as they type.
  const prevCallStateRef = useRef(callState);
  useEffect(() => {
    const prev = prevCallStateRef.current;
    if (callState === "Idle" && prev !== "Idle") {
      setEntry("");
      setCommitted(false);
    }
    prevCallStateRef.current = callState;
  }, [callState]);

  // Keyboard dialing from anywhere in the pad (Req 7.1): classify the key with
  // the pure mapping and run the matching intent. Backspace/Enter/`#` are
  // prevented from their default (page navigation / form submit) so the pad
  // owns them.
  const handleKeyDown = useCallback(
    (e: KeyboardEvent<HTMLDivElement>) => {
      if (disabled) {
        return;
      }
      // Auto-repeat guard: browsers set `KeyboardEvent.repeat` true on the
      // synthetic keydowns fired while a key is physically held. On a repeat we
      // keep the tone sounding (it is still held) but skip the dial INTENT so a
      // held key appends its digit / sends exactly once per physical press.
      if (e.repeat) {
        return;
      }
      // Start the held DTMF tone for this key (no-op for non-DTMF keys like
      // Backspace/Enter, or when already holding it). Independent of the intent
      // below — the tone is the audio layer on top of dialing.
      startTone(e.key);
      const action = dialKeyAction(e.key);
      switch (action.kind) {
        case "digit":
          pressDigit(action.digit);
          break;
        case "backspace":
          e.preventDefault();
          backspace();
          break;
        case "dial":
          e.preventDefault();
          dial();
          break;
        case "ignore":
          break;
      }
    },
    [disabled, pressDigit, backspace, dial, startTone],
  );

  // Releasing any key stops the held DTMF tone. Keyed by the held key so an
  // unrelated keyup (e.g. a modifier) does not cut a tone that is still held.
  const handleKeyUp = useCallback(
    (e: KeyboardEvent<HTMLDivElement>) => {
      if (heldKeyRef.current === e.key) {
        stopTone();
      }
    },
    [stopTone],
  );

  return (
    // The pad root is focusable and carries the keydown handler so a keyboard
    // user can type the whole number from one tab stop (Req 7.1). An accessible
    // name labels it; no on-screen instructions (PR-G3).
    <div
      className="dial-pad"
      role="group"
      aria-label="Dial pad"
      tabIndex={disabled ? -1 : 0}
      onKeyDown={handleKeyDown}
      onKeyUp={handleKeyUp}
    >
      <div
        className="dial-pad__display"
        role="status"
        aria-live="polite"
        aria-label="Dialed number"
      >
        {/* Fixed-width readout so digits land in stable slots. */}
        {entry.padEnd(HOME_NUMBER_LENGTH, "\u2013")}
      </div>
      <div className="dial-pad__keys">
        {KEYPAD_ROWS.flat().map((key) => {
          const isDigit = key >= "0" && key <= "9";
          const isSend = key === "#";
          return (
            <button
              key={key}
              type="button"
              className="dial-pad__key"
              data-letters={KEY_LETTERS[key] ?? ""}
              onClick={isSend ? dial : () => pressDigit(key)}
              // DTMF (PR-B6): pointer down sounds the held tone at this key's
              // pitch; up/leave/cancel/blur release it. This is independent of
              // the click intent above, so a key both beeps while held AND runs
              // its action (append digit, or `#` sends) on activation. Pointer
              // events cover mouse + touch uniformly. Note `*` stays `disabled`
              // per PR-B4 (inert for dialing); a disabled button receives no
              // pointer/focus events, so `*` produces no tone — the ten digits
              // and the `#` send key beep, which is the touch-tone behavior
              // that matters for dialing.
              onPointerDown={() => startTone(key)}
              onPointerUp={stopTone}
              onPointerLeave={stopTone}
              onPointerCancel={stopTone}
              // Blur only releases THIS key's tone: the previous key's blur
              // lands after the next key's pointerdown (see stopToneFor).
              onBlur={() => stopToneFor(key)}
              // Digits always clickable; `#` is the send key; `*` is inert.
              disabled={disabled || (!isDigit && !isSend)}
              aria-label={isSend ? "Place the call" : `Dial ${key}`}
            >
              {key}
            </button>
          );
        })}
      </div>
      {/* The explicit "Call" button (PR-C3) places the staged number. It is one
          of three ways to send — alongside the `#` send key and the inter-digit
          auto-dial — all of which funnel through the same `dial()`. It is a
          no-op on an incomplete number (dial() guards length) and is disabled
          while the pad is (on a non-dialable line). "Clear" beside it (PR-G3)
          erases the whole entry; it is disabled when there is nothing to
          erase. */}
      <div className="dial-pad__actions">
        <button
          type="button"
          className="dial-pad__clear"
          onClick={clear}
          disabled={disabled || entry.length === 0}
        >
          Clear
        </button>
        <button
          type="button"
          className="dial-pad__call"
          onClick={dial}
          disabled={disabled}
        >
          Call
        </button>
      </div>
    </div>
  );
});
