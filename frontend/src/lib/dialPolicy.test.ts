import { describe, expect, it } from "vitest";
import { canDial } from "./dialPolicy";
import { CALL_STATES } from "./callStateReducer";
import type { CallStateValue } from "./wsMessages";

// Shared-line lockout (PR-D1 / D-PR-D1): the home line is driven by one member
// at a time, so the dial pad + "Call" button are enabled ONLY while the line is
// Idle. Any non-Idle state (Dialing/Ringing/Active/Busy) means the shared line
// is in use and dialing is locked out for everyone in the home. Answering a
// ringing/active call is the handset-lift / Pickup path, which is NOT gated by
// canDial.
describe("canDial (PR-D1 shared-line lockout)", () => {
  it("is true only when the line is Idle", () => {
    expect(canDial("Idle")).toBe(true);
  });

  it.each<CallStateValue>(["Dialing", "Ringing", "Active", "Busy"])(
    "is false when the line is %s (shared line in use)",
    (state) => {
      expect(canDial(state)).toBe(false);
    },
  );

  it("is false for every non-Idle state in the machine", () => {
    for (const state of CALL_STATES) {
      expect(canDial(state)).toBe(state === "Idle");
    }
  });
});
