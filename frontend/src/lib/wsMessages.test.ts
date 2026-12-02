import { describe, expect, it } from "vitest";
import { heartbeat, parseServerMessage } from "./wsMessages";

describe("heartbeat", () => {
  it("encodes the outbound HEARTBEAT frame", () => {
    expect(JSON.parse(heartbeat())).toEqual({ type: "HEARTBEAT" });
  });
});

describe("parseServerMessage", () => {
  // Table-driven (it.each) — the idiomatic Vitest style; no property-based
  // testing frameworks are used (per the plan).
  it.each([
    {
      name: "a well-formed WHOS_HOME",
      raw: JSON.stringify({
        type: "WHOS_HOME",
        members: [
          { id: "m-1", name: "Alice" },
          { id: "m-2", name: "Bob" },
        ],
      }),
      want: {
        type: "WHOS_HOME",
        members: [
          { id: "m-1", name: "Alice" },
          { id: "m-2", name: "Bob" },
        ],
      },
    },
    {
      name: "an empty WHOS_HOME roster",
      raw: JSON.stringify({ type: "WHOS_HOME", members: [] }),
      want: { type: "WHOS_HOME", members: [] },
    },
    {
      name: "WHOS_HOME with a missing members field (coerced to empty)",
      raw: JSON.stringify({ type: "WHOS_HOME" }),
      want: { type: "WHOS_HOME", members: [] },
    },
    {
      name: "a RING with the caller home's name (PR-G7 caller ID)",
      raw: JSON.stringify({
        type: "RING",
        fromHome: 10002,
        fromName: "The Addams",
      }),
      want: { type: "RING", fromHome: 10002, fromName: "The Addams" },
    },
    {
      name: "a RING from an unnamed home",
      raw: JSON.stringify({ type: "RING", fromHome: 10002 }),
      want: { type: "RING", fromHome: 10002 },
    },
  ])("parses $name", ({ raw, want }) => {
    expect(parseServerMessage(raw)).toEqual(want);
  });

  it("drops malformed member entries from the roster", () => {
    const raw = JSON.stringify({
      type: "WHOS_HOME",
      members: [
        { id: "m-1", name: "Alice" },
        { id: 7 }, // malformed: non-string id, no name
        { name: "NoId" }, // malformed: missing id
        "garbage",
      ],
    });
    expect(parseServerMessage(raw)).toEqual({
      type: "WHOS_HOME",
      members: [{ id: "m-1", name: "Alice" }],
    });
  });

  // Table-driven negative cases: anything unrecognized or malformed yields null
  // so the client skips the frame instead of throwing.
  it.each([
    { name: "invalid JSON", raw: "not json" },
    { name: "a JSON primitive", raw: "42" },
    { name: "null", raw: "null" },
    { name: "an unknown message type", raw: JSON.stringify({ type: "RING" }) },
    { name: "a typeless object", raw: JSON.stringify({ members: [] }) },
  ])("returns null for $name", ({ raw }) => {
    expect(parseServerMessage(raw)).toBeNull();
  });

  // JOIN_ROOM admits this browser to the home's LiveKit room; room, token, and
  // the LiveKit url must be present non-empty strings or the frame is dropped
  // (a bad JOIN_ROOM can't drive a connect).
  it.each([
    {
      name: "a well-formed JOIN_ROOM",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: "home-10001",
        token: "tok-abc",
        url: "wss://partyline.livekit.cloud",
      }),
      want: {
        type: "JOIN_ROOM",
        room: "home-10001",
        token: "tok-abc",
        url: "wss://partyline.livekit.cloud",
      },
    },
  ])("parses $name", ({ raw, want }) => {
    expect(parseServerMessage(raw)).toEqual(want);
  });

  // MESSAGE_WAITING drives the answering-machine light: the boolean must be
  // present or the frame is dropped (Req 15.4, 15.5).
  it.each([
    {
      name: "MESSAGE_WAITING set",
      raw: JSON.stringify({ type: "MESSAGE_WAITING", waiting: true }),
      want: { type: "MESSAGE_WAITING", waiting: true },
    },
    {
      name: "MESSAGE_WAITING cleared",
      raw: JSON.stringify({ type: "MESSAGE_WAITING", waiting: false }),
      want: { type: "MESSAGE_WAITING", waiting: false },
    },
  ])("parses $name", ({ raw, want }) => {
    expect(parseServerMessage(raw)).toEqual(want);
  });

  it.each([
    {
      name: "MESSAGE_WAITING missing the waiting flag",
      raw: JSON.stringify({ type: "MESSAGE_WAITING" }),
    },
    {
      name: "MESSAGE_WAITING with a non-boolean flag",
      raw: JSON.stringify({ type: "MESSAGE_WAITING", waiting: "yes" }),
    },
  ])("returns null for $name", ({ raw }) => {
    expect(parseServerMessage(raw)).toBeNull();
  });

  // Home settings (PR-H4): HOME_UPDATED needs a string name; SESSION_REVOKED
  // is honored even without a reason.
  it("parses HOME_UPDATED and SESSION_REVOKED", () => {
    expect(
      parseServerMessage(
        JSON.stringify({ type: "HOME_UPDATED", homeName: "The Smiths" }),
      ),
    ).toEqual({ type: "HOME_UPDATED", homeName: "The Smiths" });
    expect(
      parseServerMessage(JSON.stringify({ type: "HOME_UPDATED" })),
    ).toBeNull();
    expect(
      parseServerMessage(
        JSON.stringify({ type: "SESSION_REVOKED", reason: "rekeyed" }),
      ),
    ).toEqual({ type: "SESSION_REVOKED", reason: "rekeyed" });
    expect(
      parseServerMessage(JSON.stringify({ type: "SESSION_REVOKED" })),
    ).toEqual({ type: "SESSION_REVOKED", reason: "" });
  });

  // PHONEBOOK_CHANGED is a payload-free live signal (PR-D4): the bare tag
  // decodes to the typed message; the client re-fetches contacts over REST.
  it("parses a PHONEBOOK_CHANGED signal", () => {
    expect(
      parseServerMessage(JSON.stringify({ type: "PHONEBOOK_CHANGED" })),
    ).toEqual({ type: "PHONEBOOK_CHANGED" });
  });

  // MACHINE_ANSWERED starts the caller's voicemail flow (PR-F6). It is parsed
  // strictly: every field must be present and well-typed or the frame drops.
  const MACHINE_ANSWERED = {
    type: "MACHINE_ANSWERED",
    token: "a".repeat(43),
    toHome: 10002,
    maxSeconds: 120,
    hasGreeting: true,
  };
  it("parses a MACHINE_ANSWERED offer", () => {
    expect(parseServerMessage(JSON.stringify(MACHINE_ANSWERED))).toEqual(
      MACHINE_ANSWERED,
    );
    expect(
      parseServerMessage(
        JSON.stringify({ ...MACHINE_ANSWERED, hasGreeting: false }),
      ),
    ).toEqual({ ...MACHINE_ANSWERED, hasGreeting: false });
  });

  it.each([
    { name: "a missing token", over: { token: undefined } },
    { name: "an empty token", over: { token: "" } },
    { name: "a non-string token", over: { token: 42 } },
    { name: "a missing toHome", over: { toHome: undefined } },
    { name: "a zero toHome", over: { toHome: 0 } },
    { name: "a fractional toHome", over: { toHome: 10002.5 } },
    { name: "a string toHome", over: { toHome: "10002" } },
    { name: "a missing maxSeconds", over: { maxSeconds: undefined } },
    { name: "a negative maxSeconds", over: { maxSeconds: -1 } },
    { name: "a fractional maxSeconds", over: { maxSeconds: 1.5 } },
    { name: "a missing hasGreeting", over: { hasGreeting: undefined } },
    { name: "a non-boolean hasGreeting", over: { hasGreeting: "true" } },
  ])("drops MACHINE_ANSWERED with $name", ({ over }) => {
    expect(
      parseServerMessage(JSON.stringify({ ...MACHINE_ANSWERED, ...over })),
    ).toBeNull();
  });

  const LK_URL = "ws://localhost:7880";
  it.each([
    {
      name: "JOIN_ROOM missing token",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: "home-10001",
        url: LK_URL,
      }),
    },
    {
      name: "JOIN_ROOM missing room",
      raw: JSON.stringify({ type: "JOIN_ROOM", token: "tok-abc", url: LK_URL }),
    },
    {
      name: "JOIN_ROOM missing url",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: "home-10001",
        token: "tok-abc",
      }),
    },
    {
      name: "JOIN_ROOM with an empty room",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: "",
        token: "tok-abc",
        url: LK_URL,
      }),
    },
    {
      name: "JOIN_ROOM with an empty token",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: "home-10001",
        token: "",
        url: LK_URL,
      }),
    },
    {
      name: "JOIN_ROOM with an empty url",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: "home-10001",
        token: "tok-abc",
        url: "",
      }),
    },
    {
      name: "JOIN_ROOM with a non-string room",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: 10001,
        token: "tok-abc",
        url: LK_URL,
      }),
    },
    {
      name: "JOIN_ROOM with a non-string url",
      raw: JSON.stringify({
        type: "JOIN_ROOM",
        room: "home-10001",
        token: "tok-abc",
        url: 7880,
      }),
    },
  ])("returns null for $name", ({ raw }) => {
    expect(parseServerMessage(raw)).toBeNull();
  });
});
