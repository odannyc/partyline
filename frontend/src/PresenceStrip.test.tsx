import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { CallStateValue, MemberView } from "./lib/wsMessages";
import { PresenceStrip } from "./PresenceStrip";

const ALICE: MemberView = { id: "m-1", name: "Alice" };
const BOB: MemberView = { id: "m-2", name: "Bob" };

function renderStrip(
  over: {
    whosHome?: MemberView[];
    onTheLine?: MemberView[];
    callState?: CallStateValue;
  } = {},
): void {
  render(
    <PresenceStrip
      whosHome={over.whosHome ?? []}
      onTheLine={over.onTheLine ?? []}
      callState={over.callState ?? "Idle"}
      currentMemberId={ALICE.id}
    />,
  );
}

function group(name: RegExp): HTMLElement {
  return screen.getByRole("region", { name });
}

describe("PresenceStrip (PR-H2)", () => {
  it("holds Who's Home and Who's On The Line as two distinct labeled groups", () => {
    renderStrip({ whosHome: [ALICE, BOB], onTheLine: [BOB] });
    const home = group(/who.s home/i);
    const line = group(/who.s on the line/i);
    expect(home).not.toBe(line);
    expect(
      within(home)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["Alice (you)", "Bob"]);
    expect(
      within(line)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["Bob"]);
  });

  it("shows the short empty states when nobody is home or on the line", () => {
    renderStrip();
    expect(within(group(/who.s home/i)).getByRole("status")).toHaveTextContent(
      "Nobody\u2019s home right now.",
    );
    expect(
      within(group(/who.s on the line/i)).getByRole("status"),
    ).toHaveTextContent("Line\u2019s quiet.");
  });

  it("keeps the dots and lamps decorative", () => {
    renderStrip({ whosHome: [ALICE], onTheLine: [ALICE], callState: "Active" });
    const dot = group(/who.s home/i).querySelector(".presence-chip__dot");
    const lamp = group(/who.s on the line/i).querySelector(
      ".presence-chip__lamp",
    );
    expect(dot).toHaveAttribute("aria-hidden", "true");
    expect(lamp).toHaveAttribute("aria-hidden", "true");
  });

  it.each([
    { callState: "Active" as const, lit: true },
    { callState: "Dialing" as const, lit: false },
    { callState: "Idle" as const, lit: false },
  ])("lights the on-air lamp: $callState -> $lit", ({ callState, lit }) => {
    renderStrip({ onTheLine: [BOB], callState });
    const line = group(/who.s on the line/i);
    expect(line).toHaveAttribute("data-line-active", String(lit));
    const lamp = line.querySelector(".presence-chip__lamp");
    expect(lamp?.classList.contains("presence-chip__lamp--lit")).toBe(lit);
  });
});
