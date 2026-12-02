import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { WhosHomePanel } from "./WhosHomePanel";

describe("WhosHomePanel", () => {
  it("shows an empty state when nobody is home", () => {
    render(<WhosHomePanel members={[]} />);
    expect(screen.getByRole("status")).toHaveTextContent(/nobody.s home/i);
    expect(screen.queryByRole("list")).toBeNull();
  });

  it("lists every present member by name", () => {
    render(
      <WhosHomePanel
        members={[
          { id: "m-1", name: "Alice" },
          { id: "m-2", name: "Bob" },
        ]}
      />,
    );
    const items = screen.getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual(["Alice", "Bob"]);
  });

  it("marks only the signed-in member's chip with (you)", () => {
    render(
      <WhosHomePanel
        members={[
          { id: "m-1", name: "Alice" },
          { id: "m-2", name: "Bob" },
        ]}
        currentMemberId="m-2"
      />,
    );
    const items = screen.getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual(["Alice", "Bob (you)"]);
  });

  it("renders the panel under a Who's Home heading", () => {
    render(<WhosHomePanel members={[]} />);
    expect(
      screen.getByRole("heading", { name: /who.s home/i }),
    ).toBeInTheDocument();
  });
});
