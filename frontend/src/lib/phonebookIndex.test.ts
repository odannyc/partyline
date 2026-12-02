import { describe, expect, it } from "vitest";
import {
  groupContacts,
  INDEX_LETTERS,
  indexLetter,
  sortContacts,
} from "./phonebookIndex";

const names = (list: { name: string }[]) => list.map((c) => c.name);

describe("indexLetter", () => {
  // Table-driven over the filing rule: the first letter, uppercased and with
  // accents stripped; anything that is not A–Z files under "#".
  it.each([
    { name: "Mom", want: "M" },
    { name: "mom", want: "M" },
    { name: "  zed", want: "Z" },
    { name: "Émile", want: "E" },
    { name: "911 Dispatch", want: "#" },
    { name: "@home", want: "#" },
    { name: "Ølaf", want: "#" },
    { name: "", want: "#" },
  ])("files $name under $want", ({ name, want }) => {
    expect(indexLetter(name)).toBe(want);
  });
});

describe("sortContacts", () => {
  it("sorts by name, case-insensitively, without mutating the input", () => {
    const input = [{ name: "pizza" }, { name: "Mom" }, { name: "aunt May" }];
    expect(names(sortContacts(input))).toEqual(["aunt May", "Mom", "pizza"]);
    expect(names(input)).toEqual(["pizza", "Mom", "aunt May"]);
  });
});

describe("groupContacts", () => {
  it("groups sorted contacts by letter in tab order with # last", () => {
    const groups = groupContacts([
      { name: "Pizza" },
      { name: "911 Dispatch" },
      { name: "mom" },
      { name: "Grandma" },
      { name: "Mailman" },
      { name: "#1 Fan" },
    ]);
    expect(groups.map((g) => [g.letter, names(g.contacts)])).toEqual([
      ["G", ["Grandma"]],
      ["M", ["Mailman", "mom"]],
      ["P", ["Pizza"]],
      ["#", ["#1 Fan", "911 Dispatch"]],
    ]);
  });

  it("returns no groups for an empty book", () => {
    expect(groupContacts([])).toEqual([]);
  });

  it("only ever uses the thumb-tab letters", () => {
    const groups = groupContacts([{ name: "ß" }, { name: "x" }, { name: "" }]);
    for (const g of groups) {
      expect(INDEX_LETTERS).toContain(g.letter);
    }
  });
});
