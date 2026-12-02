import { describe, expect, it } from "vitest";
import { micAvailability } from "./mediaSupport";

describe("micAvailability (PR-E3)", () => {
  // Table-driven over every combination: an insecure origin always wins; a
  // secure page is "ok" only when getUserMedia exists.
  it.each([
    {
      name: "secure context with getUserMedia",
      env: { isSecureContext: true, hasGetUserMedia: true },
      want: "ok",
    },
    {
      name: "secure context without getUserMedia",
      env: { isSecureContext: true, hasGetUserMedia: false },
      want: "unsupported",
    },
    {
      name: "insecure origin (browser hides mediaDevices)",
      env: { isSecureContext: false, hasGetUserMedia: false },
      want: "insecure-origin",
    },
    {
      name: "insecure origin even if getUserMedia is present",
      env: { isSecureContext: false, hasGetUserMedia: true },
      want: "insecure-origin",
    },
  ] as const)("reports $want for $name", ({ env, want }) => {
    expect(micAvailability(env)).toBe(want);
  });
});
