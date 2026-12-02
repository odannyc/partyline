import { forwardRef, useRef } from "react";
import { DialPad, type DialPadHandle } from "./DialPad";
import { MechanicalBell, type MechanicalBellHandle } from "./MechanicalBell";
import type { CallStateValue } from "./lib/wsMessages";
import { canDial } from "./lib/dialPolicy";

/** Which way the receiver is sitting: resting in the cradle (on-hook) or lifted
 * to the ear (off-hook). This drives the artwork (lifted vs cradled) and the
 * lift/hang-up control's accessible pressed state. */
export type HookState = "on-hook" | "off-hook";

interface HandsetProps {
  /** Receiver position. On-hook shows the handset in its cradle; off-hook lifts
   * the receiver. Defaults to on-hook. */
  hook?: HookState;
  /** The line's current call state, threaded from usePresence. It governs when
   * the dial pad is live: the shared home line is driven by one member at a
   * time (PR-D1), so dialing is allowed ONLY when the line is Idle and disabled
   * on any non-Idle state (Dialing/Ringing/Active/Busy). Defaults to Idle so a
   * bare <Handset /> is dialable. */
  callState?: CallStateValue;
  /** Lift the receiver (go off-hook) — the user grabbing the handset to get a
   * dial tone or answer a ringing call. */
  onLift?: () => void;
  /** Set the receiver back down (go on-hook). */
  onHangUp?: () => void;
  /** Forwarded to the dial pad: committing a complete 5-digit Home Number. */
  onDial?: (homeNumber: number) => void;
}

/** Build the SVG path for a coiled handset cord: a projected helix whose
 * loops overlap, read top to bottom. */
function coilPath(
  turns: number,
  cx: number,
  top: number,
  radius: number,
  pitch: number,
  rise: number,
): string {
  const stepsPerTurn = 16;
  const points: string[] = [];
  for (let i = 0; i <= turns * stepsPerTurn; i += 1) {
    const t = (i / stepsPerTurn) * 2 * Math.PI;
    const x = cx + radius * Math.sin(t);
    const y = top + (t / (2 * Math.PI)) * pitch + rise * (1 - Math.cos(t));
    points.push(`${x.toFixed(1)} ${y.toFixed(1)}`);
  }
  return `M${cx} 0L${points.join("L")}L${cx} 100`;
}

const CORD_PATH = coilPath(12, 20, 4, 13, 7, 3);

/** The 2554 receiver hanging vertically: earpiece cup on top, a narrow
 * handle, the mouthpiece cup below (PR-G1). Decorative only. */
const RECEIVER_ART = (
  <svg
    className="handset__receiver"
    viewBox="0 0 60 200"
    aria-hidden="true"
    focusable="false"
  >
    <path
      className="handset__receiver-shell"
      d="M14 4H46Q58 4 58 18V34Q58 46 44 48L40 50V150L44 152Q58 154 58 166V182Q58 196 46 196H14Q2 196 2 182V166Q2 154 16 152L20 150V50L16 48Q2 46 2 34V18Q2 4 14 4Z"
    />
    <rect x="34" y="52" width="5" height="96" rx="2" opacity="0.14" />
    <rect x="7" y="9" width="6" height="32" rx="3" fill="#fff" opacity="0.35" />
    <rect
      x="23"
      y="54"
      width="4"
      height="92"
      rx="2"
      fill="#fff"
      opacity="0.3"
    />
    <rect
      x="7"
      y="159"
      width="6"
      height="32"
      rx="3"
      fill="#fff"
      opacity="0.35"
    />
  </svg>
);

/** The coiled cord from the bottom of the receiver into the body. */
const COILED_CORD = (
  <svg
    className="handset__cord"
    viewBox="0 0 40 112"
    aria-hidden="true"
    focusable="false"
  >
    <path className="handset__cord-shadow" d={CORD_PATH} />
    <path className="handset__cord-strand" d={CORD_PATH} />
    <circle className="handset__cord-grommet" cx="20" cy="104" r="5" />
  </svg>
);

/** A small cobweb in the top corner of the face: the spooky theme as an
 * accent on the 2554 body (Req 11.1, PR-G1). */
const COBWEB = (
  <svg
    className="handset__web"
    viewBox="0 0 40 40"
    aria-hidden="true"
    focusable="false"
  >
    <path d="M40 0L0 0M40 0L6 18M40 0L16 32M40 0L28 38M40 0L40 40" />
    <path d="M30 0Q32 5 34 7Q35 11 36 15Q37 18 40 21" />
    <path d="M18 0Q22 8 25 13Q28 21 30 26Q34 31 40 32" />
    <path d="M7 0Q12 10 13 15Q17 25 20 28Q25 35 32 39" />
  </svg>
);

/**
 * A Western Electric 2554 style wall phone (PR-G1): a tall harvest-gold body
 * with the twelve-key Touch-Tone pad set into its face, and the receiver
 * hanging vertically on the side hook, joined by a coiled cord. Lifting the
 * receiver swings it off the hook (CSS transform, disabled under reduced
 * motion). The mechanical bell sits on the face as a ringer badge and rattles
 * the body while ringing. The lift/receiver-down control
 * toggles the on/off-hook state (artwork + a lifted/cradled class), with the
 * hook state carried by the control's aria-pressed for assistive tech,
 * matching a real phone where you lift the receiver, get a dial tone, and dial.
 * The receiver artwork conveys the hook state visually. The dial pad is live
 * only while the shared home line is Idle — on-hook OR off-hook (PR-C2) — and
 * disabled on ANY non-Idle state (Dialing/Ringing/Active/Busy) because the
 * shared line is driven by one member at a time (PR-D1); the lift/answer
 * control stays available so a housemate can still pick up a ringing/active
 * call. Ref forwards the bell handle so the call layer can ring/stop it on RING
 * without this component owning call state.
 *
 * Validates: Requirement 7.1 (skeuomorphic handset with a dial pad), the
 * on/off-hook interaction, and PR-G1 (2554 wall phone look).
 */
export const Handset = forwardRef<MechanicalBellHandle, HandsetProps>(
  function Handset(
    { hook = "on-hook", callState = "Idle", onLift, onHangUp, onDial },
    bellRef,
  ) {
    const offHook = hook === "off-hook";
    // On-hook dialing (PR-C2, supersedes PR-B4's lift-first rule): the dial pad
    // accepts digits whenever the line is dialable, whether the receiver is
    // on-hook or off-hook. A member can key in a number first and then place
    // the call — placing it lifts the receiver as part of connecting. Per the
    // shared-line lockout (PR-D1) the line is driven by one member at a time, so
    // the pad is dialable ONLY while the line is Idle and disabled on any
    // non-Idle state (Dialing/Ringing/Active/Busy) — a housemate must not dial
    // over a line already in use. Lifting the receiver to ANSWER/JOIN is the
    // separate hook control below and is not gated here.
    const dialEnabled = canDial(callState);
    const dialPadRef = useRef<DialPadHandle>(null);

    // Hook switch (PR-G3). Lifting on an Idle line with a complete number
    // places that call (as if Call were pressed, so no dial tone); otherwise
    // the lift goes off-hook as before. Hanging up always clears the readout,
    // including when a number was typed but never dialed.
    const handleHook = () => {
      if (offHook) {
        onHangUp?.();
        dialPadRef.current?.clear();
        return;
      }
      if (callState === "Idle" && dialPadRef.current?.dialIfComplete()) {
        return;
      }
      onLift?.();
    };

    return (
      <section
        aria-label="Retro handset"
        className={`handset handset--${hook}`}
        data-hook={hook}
      >
        {/* The side channel: the hookswitch, the receiver hanging vertically
            on it, and the coiled cord running down into the body. The
            receiver artwork lives inside the hook button so clicking the
            receiver lifts it; the button's visible label is its accessible
            name. */}
        <div className="handset__cradle">
          <span className="handset__hook-prong" aria-hidden="true" />
          <button
            type="button"
            className="handset__hook"
            aria-pressed={offHook}
            onClick={handleHook}
          >
            {RECEIVER_ART}
            <span className="handset__hook-label">
              {offHook ? "Hang up" : "Lift handset"}
            </span>
          </button>
          {COILED_CORD}
        </div>

        {/* The phone's face: ringer badge, number window and keypad, and the
            speaker slots along the bottom. */}
        <div className="handset__face">
          {COBWEB}
          <div className="handset__bell-row">
            <MechanicalBell ref={bellRef} />
          </div>
          <DialPad
            ref={dialPadRef}
            onDial={onDial}
            disabled={!dialEnabled}
            callState={callState}
          />
          <div className="handset__grille" aria-hidden="true">
            <span />
            <span />
            <span />
          </div>
        </div>
      </section>
    );
  },
);
