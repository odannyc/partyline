import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { WhosOnTheLinePanel } from "./WhosOnTheLinePanel";

describe("WhosOnTheLinePanel", () => {
  it("shows a quiet empty state when the line is idle", () => {
    render(<WhosOnTheLinePanel />);
    expect(screen.getByRole("status")).toHaveTextContent("Line\u2019s quiet.");
    expect(screen.queryByRole("list")).toBeNull();
  });

  it("renders under a distinct Who's On The Line heading", () => {
    render(<WhosOnTheLinePanel />);
    expect(
      screen.getByRole("heading", { name: /who.s on the line/i }),
    ).toBeInTheDocument();
  });

  it("lists every participant by name when populated", () => {
    render(
      <WhosOnTheLinePanel
        members={[
          { id: "m-1", name: "Alice" },
          { id: "m-2", name: "Bob" },
        ]}
      />,
    );
    const items = screen.getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual(["Alice", "Bob"]);
  });
});
