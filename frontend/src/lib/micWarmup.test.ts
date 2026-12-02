import { afterEach, describe, expect, it, vi } from "vitest";
import { warmUpMicrophone } from "./micWarmup";

// warmUpMicrophone primes microphone permission and immediately releases the
// stream. These tests pin the three contract points PR-B3 relies on: it is a
// no-op where there is no media layer (jsdom), it stops every obtained track
// (we want permission, not a held stream), and a rejection is swallowed so a
// denial never surfaces as an error.

/** Install a fake navigator.mediaDevices for the duration of a test, returning
 * a restore function. jsdom does not expose mediaDevices, so we define it. */
function withMediaDevices(
  getUserMedia: ((c: unknown) => Promise<MediaStream>) | undefined,
): () => void {
  const original = Object.getOwnPropertyDescriptor(navigator, "mediaDevices");
  Object.defineProperty(navigator, "mediaDevices", {
    configurable: true,
    value: getUserMedia === undefined ? undefined : { getUserMedia },
  });
  return () => {
    if (original) {
      Object.defineProperty(navigator, "mediaDevices", original);
    } else {
      // Remove the property we added so other tests see a clean navigator.
      // @ts-expect-error deleting an optional DOM property for test cleanup
      delete navigator.mediaDevices;
    }
  };
}

describe("warmUpMicrophone", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("is a no-op when navigator.mediaDevices is absent (jsdom)", async () => {
    const restore = withMediaDevices(undefined);
    try {
      // Must resolve (not throw) with no media layer present.
      await expect(warmUpMicrophone()).resolves.toBeUndefined();
    } finally {
      restore();
    }
  });

  it("requests audio and stops every obtained track", async () => {
    const stopA = vi.fn();
    const stopB = vi.fn();
    const tracks = [{ stop: stopA }, { stop: stopB }];
    const getTracks = vi.fn(() => tracks);
    const getUserMedia = vi.fn(async (constraints: unknown) => {
      expect(constraints).toEqual({ audio: true });
      return { getTracks } as unknown as MediaStream;
    });
    const restore = withMediaDevices(getUserMedia);
    try {
      await warmUpMicrophone();
      expect(getUserMedia).toHaveBeenCalledTimes(1);
      // Only the permission was wanted: every track is released immediately.
      expect(stopA).toHaveBeenCalledTimes(1);
      expect(stopB).toHaveBeenCalledTimes(1);
    } finally {
      restore();
    }
  });

  it("swallows a rejection (denied mic is non-fatal)", async () => {
    const getUserMedia = vi.fn(async () => {
      throw new DOMException("Permission denied", "NotAllowedError");
    });
    const restore = withMediaDevices(getUserMedia);
    try {
      // The rejection is caught inside the helper; the promise resolves.
      await expect(warmUpMicrophone()).resolves.toBeUndefined();
      expect(getUserMedia).toHaveBeenCalledTimes(1);
    } finally {
      restore();
    }
  });
});
