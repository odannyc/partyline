import { describe, expect, it } from "vitest";
import {
  CALL_STATES,
  INITIAL_CALL_STATE,
  callStateReducer,
  isCallStateValue,
} from "./callStateReducer";
import type { CallStateValue, ServerMsg } from "./wsMessages";

// Helpers that build each inbound event the reducer may see, so the sequence
// tables below read as a script of signaling the backend pushed.
const callState = (state: CallStateValue): ServerMsg => ({
  type: "CALL_STATE",
  state,
});
const ring = (fromHome: number): ServerMsg => ({ type: "RING", fromHome });
const stopRing = (): ServerMsg => ({ type: "STOP_RING" });
const whosHome = (): ServerMsg => ({ type: "WHOS_HOME", members: [] });
const onTheLine = (): ServerMsg => ({ type: "ON_THE_LINE", members: [] });

describe("callStateReducer", () => {
  // Table-driven (it.each) — the idiomatic Vitest approach; no property-based
  // testing frameworks are used (per the plan). Each row is a scripted sequence
  // of signaling events; after the whole sequence the reducer must hold exactly
  // the expected one of the five valid states, and at EVERY step the tracked
  // value must stay within the valid set and match what the backend's machine
  // reported (Req 8.1, 8.4).
  it.each<{
    name: string;
    events: ServerMsg[];
    want: CallStateValue;
  }>([
    {
      // 8.1: a CALL_STATE of Ringing (inbound call) tracks to Ringing.
      name: "inbound ring tracks to Ringing",
      events: [callState("Ringing")],
      want: "Ringing",
    },
    {
      // 8.1: dialing out tracks to Dialing.
      name: "outbound dial tracks to Dialing",
      events: [callState("Dialing")],
      want: "Dialing",
    },
    {
      // 8.4: a ringing line picked up tracks Ringing -> Active, following the
      // backend's pickup transition, with the bell silenced in between.
      name: "ringing then pickup tracks to Active",
      events: [callState("Ringing"), stopRing(), callState("Active")],
      want: "Active",
    },
    {
      // Full outbound lifecycle: Dialing -> Active -> Idle, exactly mirroring
      // the machine's dial/pickup/hangup edges.
      name: "dial, active, hangup returns to Idle",
      events: [callState("Dialing"), callState("Active"), callState("Idle")],
      want: "Idle",
    },
    {
      // A competing dial against a busy line tracks to Busy, then back to Idle
      // when the busy caller hangs up (Busy -> Idle).
      name: "busy then hangup returns to Idle",
      events: [callState("Busy"), callState("Idle")],
      want: "Idle",
    },
    {
      // Non-CALL_STATE events never move the tracked state: a RING fires the
      // bell and an ON_THE_LINE/WHOS_HOME updates a roster, but the line state
      // only follows CALL_STATE. Here the state stays at whatever CALL_STATE
      // last set despite the noise around it.
      name: "roster and ring events do not change the tracked state",
      events: [
        callState("Active"),
        ring(10002),
        whosHome(),
        onTheLine(),
        stopRing(),
      ],
      want: "Active",
    },
    {
      // A garbled CALL_STATE payload is ignored, so the tracked state is
      // preserved rather than escaping the valid set.
      name: "an invalid CALL_STATE payload is ignored",
      events: [
        callState("Ringing"),
        { type: "CALL_STATE", state: "Nonsense" } as unknown as ServerMsg,
      ],
      want: "Ringing",
    },
    {
      // A long party-line-shaped sequence stays Active across joins/drops
      // (ON_THE_LINE churn) because the backend keeps reporting Active, then
      // tears down to Idle on the final CALL_STATE.
      name: "party-line churn stays Active until torn down",
      events: [
        callState("Dialing"),
        callState("Active"),
        onTheLine(),
        onTheLine(),
        callState("Active"),
        callState("Idle"),
      ],
      want: "Idle",
    },
  ])("holds a single valid state through '$name'", ({ events, want }) => {
    let state: CallStateValue = INITIAL_CALL_STATE;
    // The resting state before any event is already one of the five.
    expect(isCallStateValue(state)).toBe(true);

    for (const event of events) {
      state = callStateReducer(state, event);
      // Invariant: after every step the tracked state is exactly one of the
      // five valid states — never undefined, never a stray string.
      expect(isCallStateValue(state)).toBe(true);
      expect(CALL_STATES).toContain(state);
    }

    expect(state).toBe(want);
  });

  // Table-driven cross-check of the single-event edges: for each of the five
  // valid states the backend can report, a CALL_STATE frame adopts exactly that
  // state regardless of where the reducer started (the backend owns the machine;
  // the frontend mirrors it).
  it.each(CALL_STATES)(
    "adopts the backend-reported state '%s' from any prior state",
    (target) => {
      for (const prior of CALL_STATES) {
        expect(callStateReducer(prior, callState(target))).toBe(target);
      }
    },
  );

  // Non-CALL_STATE events are inert for the call state, proven per event type.
  it.each<{ name: string; event: ServerMsg }>([
    { name: "RING", event: ring(10002) },
    { name: "STOP_RING", event: stopRing() },
    { name: "WHOS_HOME", event: whosHome() },
    { name: "ON_THE_LINE", event: onTheLine() },
  ])("leaves the tracked state unchanged on a $name event", ({ event }) => {
    for (const prior of CALL_STATES) {
      expect(callStateReducer(prior, event)).toBe(prior);
    }
  });
});
