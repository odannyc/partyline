/**
 * Pure call-state reducer for the frontend.
 *
 * The backend is the authority on a home's line state: it drives the five-state
 * machine (Idle, Ringing, Dialing, Active, Busy) and pushes the current state
 * to each browser as a CALL_STATE frame. The frontend's job is only to TRACK
 * what the backend reports — it never invents a transition on its own. This
 * reducer is that tracker, factored out of usePresence as a pure function so it
 * can be tested directly: given the current tracked state and an inbound
 * signaling event, it returns the next tracked state.
 *
 * Keeping it pure (no React, no socket) means the "the tracked state is always
 * exactly one of the five valid states and follows the backend's machine"
 * invariant (Req 8.1, 8.4) can be asserted over scripted event sequences
 * without rendering a component or opening a connection.
 */

import type { CallStateValue, ServerMsg } from "./wsMessages";

/** The five valid call states, as a readonly tuple, so tests and guards can
 * enumerate the exact set the tracked state must always belong to. */
export const CALL_STATES = [
  "Idle",
  "Ringing",
  "Dialing",
  "Active",
  "Busy",
] as const;

/** The resting state before any CALL_STATE has arrived (and after an identity
 * change resets the hook): a free line. */
export const INITIAL_CALL_STATE: CallStateValue = "Idle";

/** isCallStateValue narrows an arbitrary value to one of the five valid states.
 * Exposed so tests can assert the invariant that the tracked state never
 * escapes the set. */
export function isCallStateValue(value: unknown): value is CallStateValue {
  return (CALL_STATES as readonly string[]).includes(value as string);
}

/**
 * callStateReducer computes the next tracked call state from the current one and
 * an inbound server event.
 *
 * Only CALL_STATE carries a line state, so it is the sole event that changes the
 * tracked value — and it adopts exactly what the backend sent (the backend owns
 * the machine, so the frontend mirrors its transition rather than re-deriving
 * it). A CALL_STATE whose payload is not one of the five valid states is
 * ignored, so a garbled frame can never drive the UI into an unknown state.
 * Every other event (WHOS_HOME, RING, STOP_RING, ON_THE_LINE) leaves the call
 * state untouched: those drive the roster or the bell, not the line state.
 */
export function callStateReducer(
  state: CallStateValue,
  event: ServerMsg,
): CallStateValue {
  switch (event.type) {
    case "CALL_STATE":
      // The parser already narrows event.state to CallStateValue, but we guard
      // again so this reducer is safe to call with any ServerMsg-shaped value.
      return isCallStateValue(event.state) ? event.state : state;
    default:
      return state;
  }
}
