/**
 * Pure keyboard mapping for the dial pad (accessibility — Req 7.1: dialing is
 * fully operable from the keyboard alone).
 *
 * A keyboard user should be able to type a Home Number, press Backspace to
 * erase, and press Enter (or `#`, the landline "send" key) to place the call
 * WITHOUT tabbing to each individual key. `dialKeyAction` classifies a raw key
 * string (the `KeyboardEvent.key` value) into one of the dial pad's four
 * intents, so the component can run the same mapping no matter where focus sits
 * inside the pad.
 *
 * Kept as a PURE function (no DOM, no React) so the keyboard contract is
 * table-tested directly over representative keys.
 */

/** What a pressed key means to the dial pad. */
export type DialKeyAction =
  /** Append this digit ("0".."9") to the entry. */
  | { kind: "digit"; digit: string }
  /** Erase the last digit (Backspace / Delete). */
  | { kind: "backspace" }
  /** Commit the staged number now (Enter or the `#` "send" key). */
  | { kind: "dial" }
  /** A key the dial pad does not act on (let the browser handle it). */
  | { kind: "ignore" };

/**
 * dialKeyAction maps a `KeyboardEvent.key` to the dial pad intent it triggers.
 * Digits 0-9 enter the number; Backspace and Delete erase; Enter and `#` place
 * the call now (`#` is the landline "send" key). Everything else — including
 * the decorative `*` key, which is inert — is ignored so the browser's own
 * handling (Tab, arrows, shortcuts) is never swallowed.
 */
export function dialKeyAction(key: string): DialKeyAction {
  if (key.length === 1 && key >= "0" && key <= "9") {
    return { kind: "digit", digit: key };
  }
  if (key === "Backspace" || key === "Delete") {
    return { kind: "backspace" };
  }
  if (key === "Enter" || key === "#") {
    return { kind: "dial" };
  }
  return { kind: "ignore" };
}
