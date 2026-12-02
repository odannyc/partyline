import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Phonebook } from "./Phonebook";
import { ApiError } from "./lib/api";
import * as api from "./lib/api";
import type { Contact } from "./lib/api";

const HOME = 10001;

function contact(over: Partial<Contact> = {}): Contact {
  return { id: "c1", homeNumber: HOME, name: "Mom", number: 10002, ...over };
}

describe("Phonebook", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("loads and lists the owning home's contacts", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([
      contact({ id: "c1", name: "Mom", number: 10002 }),
      contact({ id: "c2", name: "Pizza", number: 55555 }),
    ]);

    render(<Phonebook homeNumber={HOME} />);

    expect(await screen.findByText("Mom")).toBeInTheDocument();
    expect(screen.getByText("Pizza")).toBeInTheDocument();
    // The list is scoped to the owning home (Req 6.2, 6.5).
    expect(api.listContacts).toHaveBeenCalledWith(HOME);
  });

  it("shows an empty state when there are no contacts", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    render(<Phonebook homeNumber={HOME} />);
    expect(await screen.findByText(/no saved contacts/i)).toBeInTheDocument();
  });

  // Table-driven (it.each) client-side validation — the idiomatic Vitest
  // approach; no property-based testing frameworks are used (per the plan).
  // Covers Req 6.6 (invalid 5-digit number rejected) and the empty-name guard.
  it.each([
    { name: "", number: "10002", reason: /enter a name/i },
    { name: "Bob", number: "9999", reason: /valid 5-digit home number/i },
    { name: "Bob", number: "", reason: /valid 5-digit home number/i },
  ])(
    "rejects an invalid contact (name=$name number=$number) without calling the backend",
    async ({ name, number, reason }) => {
      vi.spyOn(api, "listContacts").mockResolvedValue([]);
      const add = vi.spyOn(api, "addContact");
      render(<Phonebook homeNumber={HOME} />);
      await screen.findByText(/no saved contacts/i);

      if (name !== "") {
        fireEvent.change(screen.getByLabelText(/name/i), {
          target: { value: name },
        });
      }
      if (number !== "") {
        fireEvent.change(screen.getByLabelText(/number/i), {
          target: { value: number },
        });
      }
      fireEvent.click(screen.getByRole("button", { name: /add contact/i }));

      expect(await screen.findByRole("alert")).toHaveTextContent(reason);
      expect(add).not.toHaveBeenCalled();
    },
  );

  it("adds a valid contact and refreshes the list", async () => {
    const list = vi
      .spyOn(api, "listContacts")
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([contact({ name: "Grandma", number: 12345 })]);
    const add = vi
      .spyOn(api, "addContact")
      .mockResolvedValue(contact({ name: "Grandma", number: 12345 }));

    render(<Phonebook homeNumber={HOME} />);
    await screen.findByText(/no saved contacts/i);

    fireEvent.change(screen.getByLabelText(/name/i), {
      target: { value: "Grandma" },
    });
    fireEvent.change(screen.getByLabelText(/number/i), {
      target: { value: "12345" },
    });
    fireEvent.click(screen.getByRole("button", { name: /add contact/i }));

    await waitFor(() =>
      expect(add).toHaveBeenCalledWith(HOME, {
        name: "Grandma",
        number: 12345,
      }),
    );
    expect(await screen.findByText("Grandma")).toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(2);
  });

  it("dials a contact's target number from the phonebook (Req 6.4)", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([
      contact({ name: "Mom", number: 10002 }),
    ]);
    const onDial = vi.fn();
    render(<Phonebook homeNumber={HOME} onDial={onDial} />);

    fireEvent.click(await screen.findByRole("button", { name: /dial mom/i }));
    expect(onDial).toHaveBeenCalledWith(10002);
  });

  it("edits an existing contact in place (Req 6.3)", async () => {
    vi.spyOn(api, "listContacts")
      .mockResolvedValueOnce([contact({ name: "Mom", number: 10002 })])
      .mockResolvedValueOnce([contact({ name: "Mother", number: 10003 })]);
    const update = vi
      .spyOn(api, "updateContact")
      .mockResolvedValue(contact({ name: "Mother", number: 10003 }));

    render(<Phonebook homeNumber={HOME} />);
    fireEvent.click(await screen.findByRole("button", { name: /edit mom/i }));

    const nameInput = screen.getByLabelText(/name/i) as HTMLInputElement;
    expect(nameInput.value).toBe("Mom");
    fireEvent.change(nameInput, { target: { value: "Mother" } });
    fireEvent.change(screen.getByLabelText(/number/i), {
      target: { value: "10003" },
    });
    fireEvent.click(screen.getByRole("button", { name: /save changes/i }));

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith(HOME, "c1", {
        name: "Mother",
        number: 10003,
      }),
    );
    expect(await screen.findByText("Mother")).toBeInTheDocument();
  });

  it("deletes a contact (Req 6.3)", async () => {
    vi.spyOn(api, "listContacts")
      .mockResolvedValueOnce([contact({ name: "Mom", number: 10002 })])
      .mockResolvedValueOnce([]);
    const del = vi.spyOn(api, "deleteContact").mockResolvedValue();

    render(<Phonebook homeNumber={HOME} />);
    fireEvent.click(await screen.findByRole("button", { name: /delete mom/i }));

    await waitFor(() => expect(del).toHaveBeenCalledWith(HOME, "c1"));
    expect(await screen.findByText(/no saved contacts/i)).toBeInTheDocument();
  });

  it("surfaces a backend rejection as an inline error", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([]);
    vi.spyOn(api, "addContact").mockRejectedValue(
      new ApiError(400, "contact number must be a valid 5-digit home number"),
    );
    render(<Phonebook homeNumber={HOME} />);
    await screen.findByText(/no saved contacts/i);

    fireEvent.change(screen.getByLabelText(/name/i), {
      target: { value: "Bob" },
    });
    fireEvent.change(screen.getByLabelText(/number/i), {
      target: { value: "10002" },
    });
    fireEvent.click(screen.getByRole("button", { name: /add contact/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /valid 5-digit home number/i,
    );
  });

  it("re-fetches the home's contacts when the reload token changes (PR-D4)", async () => {
    const list = vi
      .spyOn(api, "listContacts")
      .mockResolvedValueOnce([contact({ name: "Mom", number: 10002 })])
      .mockResolvedValueOnce([
        contact({ name: "Mom", number: 10002 }),
        contact({ id: "c2", name: "Grandma", number: 12345 }),
      ]);

    const { rerender } = render(
      <Phonebook homeNumber={HOME} reloadToken={0} />,
    );
    // Initial mount fetches once (the starting token is not a change).
    expect(await screen.findByText("Mom")).toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(1);

    // A live PHONEBOOK_CHANGED push bumps the token: the list re-fetches and the
    // newly added contact (made by another member) appears without a manual
    // refresh — still scoped to this home.
    rerender(<Phonebook homeNumber={HOME} reloadToken={1} />);
    expect(await screen.findByText("Grandma")).toBeInTheDocument();
    expect(list).toHaveBeenCalledTimes(2);
    expect(list).toHaveBeenLastCalledWith(HOME);
  });

  it("does not re-fetch on mount for the starting reload token (no duplicate)", async () => {
    const list = vi
      .spyOn(api, "listContacts")
      .mockResolvedValue([contact({ name: "Mom", number: 10002 })]);

    render(<Phonebook homeNumber={HOME} reloadToken={5} />);
    expect(await screen.findByText("Mom")).toBeInTheDocument();
    // Only the mount fetch fires; the reload-token effect skips the first render.
    expect(list).toHaveBeenCalledTimes(1);
  });

  it("lists contacts alphabetically under letter headings, with # last (PR-H3)", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([
      contact({ id: "c1", name: "pizza", number: 55555 }),
      contact({ id: "c2", name: "Mom", number: 10002 }),
      contact({ id: "c3", name: "911 Dispatch", number: 99999 }),
      contact({ id: "c4", name: "mailman", number: 10004 }),
    ]);
    render(<Phonebook homeNumber={HOME} />);
    await screen.findByText("Mom");

    const headings = screen.getAllByRole("heading", { level: 3 });
    expect(headings.map((h) => h.textContent)).toEqual(["M", "P", "#"]);
    // Each heading's section lists its contacts in name order.
    const section = (letter: string) =>
      within(headings.find((h) => h.textContent === letter)!.parentElement!)
        .getAllByRole("listitem")
        .map(
          (li) =>
            li.querySelector(".phonebook-contact__name")?.textContent ?? "",
        );
    expect(section("M")).toEqual(["mailman", "Mom"]);
    expect(section("P")).toEqual(["pizza"]);
    expect(section("#")).toEqual(["911 Dispatch"]);
  });

  it("offers A-Z and # thumb tabs, disabling letters with no contacts", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([
      contact({ id: "c1", name: "Mom", number: 10002 }),
      contact({ id: "c2", name: "911 Dispatch", number: 99999 }),
    ]);
    render(<Phonebook homeNumber={HOME} />);
    await screen.findByText("Mom");

    const index = screen.getByRole("navigation", { name: /phonebook index/i });
    expect(within(index).getAllByRole("button")).toHaveLength(27);
    expect(screen.getByRole("button", { name: "Jump to M" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Jump to #" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Jump to A" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Jump to Z" })).toBeDisabled();
  });

  it("jumps to a letter's section when its tab is picked", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([
      contact({ id: "c1", name: "Aunt May", number: 10003 }),
      contact({ id: "c2", name: "Pizza", number: 55555 }),
    ]);
    render(<Phonebook homeNumber={HOME} />);
    await screen.findByText("Pizza");

    const heading = screen.getByRole("heading", { level: 3, name: "P" });
    // jsdom has no layout; stub the entries container's scroll to observe it.
    const entries = heading.closest<HTMLElement>(".phonebook-entries")!;
    const scrollTo = vi.fn();
    entries.scrollTo = scrollTo as typeof entries.scrollTo;

    fireEvent.click(screen.getByRole("button", { name: "Jump to P" }));

    expect(heading).toHaveFocus();
    expect(scrollTo).toHaveBeenCalledWith(
      expect.objectContaining({ top: heading.offsetTop }),
    );
  });

  it("keeps each contact's dial action tied to its own number", async () => {
    vi.spyOn(api, "listContacts").mockResolvedValue([
      contact({ id: "c1", name: "Mom", number: 10002 }),
      contact({ id: "c2", name: "Pizza", number: 55555 }),
    ]);
    const onDial = vi.fn();
    render(<Phonebook homeNumber={HOME} onDial={onDial} />);

    const pizzaRow = (await screen.findByText("Pizza")).closest("li")!;
    fireEvent.click(within(pizzaRow).getByRole("button", { name: /dial/i }));
    expect(onDial).toHaveBeenCalledWith(55555);
  });
});
