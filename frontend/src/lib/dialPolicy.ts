import type { CallStateValue } from "./wsMessages";

/** canDial reports whether the dial pad should accept input for a given call
 * state. The line is shared per home and driven by one member at a time
 * (PR-D1): dialing is allowed ONLY while the line is Idle. The moment any
 * member moves the line off Idle — Dialing, Ringing, Active, or Busy — the
 * shared line is in use, so the dial pad + "Call" button are disabled for
 * EVERYONE in the home (the member who moved it off Idle is already mid-call;
 * housemates must not dial over it). This tightens the previous Idle||Dialing
 * rule: the pad is now disabled on Dialing too. Answering/joining a ringing or
 * active call is a separate path (the handset lift / Pickup) and is NOT gated
 * by this. Kept in its own module (not the Handset component file) so it can be
 * shared without tripping React Fast Refresh's component-only-export rule. */
export function canDial(callState: CallStateValue): boolean {
  return callState === "Idle";
}
