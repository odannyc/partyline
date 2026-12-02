import { describe, expect, it } from "vitest";
import { dialKeyAction } from "./dialKeys";

describe("dialKeyAction", () => {
  // Table-driven over representative keys: digits enter, Backspace/Delete
  // erase, Enter and `#` place the call (the landline "send" key), everything
  // else (including the inert * key, letters, and navigation keys) is ignored
  // so the browser keeps handling them.
  it.each([
    { key: "0", want: { kind: "digit", digit: "0" } },
    { key: "5", want: { kind: "digit", digit: "5" } },
    { key: "9", want: { kind: "digit", digit: "9" } },
    { key: "Backspace", want: { kind: "backspace" } },
    { key: "Delete", want: { kind: "backspace" } },
    { key: "Enter", want: { kind: "dial" } },
    { key: "#", want: { kind: "dial" } },
    { key: "*", want: { kind: "ignore" } },
    { key: "a", want: { kind: "ignore" } },
    { key: "Tab", want: { kind: "ignore" } },
    { key: "ArrowLeft", want: { kind: "ignore" } },
    { key: " ", want: { kind: "ignore" } },
    // A multi-char key whose first char is a digit must not be treated as a
    // digit (guards against e.g. "10" style values).
    { key: "10", want: { kind: "ignore" } },
  ])("maps $key to $want.kind", ({ key, want }) => {
    expect(dialKeyAction(key)).toEqual(want);
  });
});
