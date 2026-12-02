import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AnsweringMachinePanel } from "./AnsweringMachinePanel";
import { ApiError } from "./lib/api";
import * as api from "./lib/api";
import type { Message } from "./lib/api";

const HOME = 10001;

function message(over: Partial<Message> = {}): Message {
  return {
    id: "m1",
    homeNumber: HOME,
    fromHome: 10002,
    played: false,
    createdAt: "2026-10-31T00:00:00Z",
    ...over,
  };
}

describe("AnsweringMachinePanel", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("loads and lists the owning home's messages (Req 15.1)", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([
      message({ id: "m1", fromHome: 10002 }),
      message({ id: "m2", fromHome: null }),
    ]);

    render(<AnsweringMachinePanel homeNumber={HOME} />);

    expect(await screen.findByText("From 10002")).toBeInTheDocument();
    expect(screen.getByText("Unknown caller")).toBeInTheDocument();
    // The read is scoped to the owning home (Req 15.1).
    expect(api.listMessages).toHaveBeenCalledWith(HOME);
  });

  it("shows an empty state when the inbox is empty", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([]);
    render(<AnsweringMachinePanel homeNumber={HOME} />);
    expect(await screen.findByText(/no messages yet/i)).toBeInTheDocument();
  });

  // Table-driven (it.each): the message-waiting light reflects whether any
  // unplayed message remains. The parent-supplied live indicator wins (Req
  // 15.4, 15.5); when omitted the panel derives it from the loaded list.
  it.each([
    {
      name: "live indicator on lights it",
      waiting: true,
      list: [message({ played: true })],
      wantOn: true,
    },
    {
      name: "live indicator off clears it even with an unplayed message",
      waiting: false,
      list: [message({ played: false })],
      wantOn: false,
    },
    {
      name: "derived on from an unplayed message when no live indicator",
      waiting: undefined,
      list: [message({ played: false })],
      wantOn: true,
    },
    {
      name: "derived off when every message is played",
      waiting: undefined,
      list: [message({ played: true })],
      wantOn: false,
    },
    {
      name: "derived off on an empty inbox",
      waiting: undefined,
      list: [],
      wantOn: false,
    },
  ])("message-waiting light: $name", async ({ waiting, list, wantOn }) => {
    vi.spyOn(api, "listMessages").mockResolvedValue(list);
    render(
      <AnsweringMachinePanel homeNumber={HOME} messageWaiting={waiting} />,
    );
    // Wait for the load to settle so the derived path sees the list.
    await waitFor(() => expect(api.listMessages).toHaveBeenCalled());

    const light = await screen.findByRole("status", {
      name: wantOn ? /messages waiting/i : /no messages waiting/i,
    });
    expect(light).toHaveAttribute("data-waiting", String(wantOn));
  });

  it("plays a message, marking it played and streaming its audio (Req 15.2)", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([
      message({ id: "m1", fromHome: 10002, played: false }),
    ]);
    render(<AnsweringMachinePanel homeNumber={HOME} />);

    fireEvent.click(
      await screen.findByRole("button", { name: /play message/i }),
    );

    const player = (await screen.findByLabelText(
      /message playback/i,
    )) as HTMLAudioElement;
    expect(player).toHaveAttribute("src", api.playMessageUrl(HOME, "m1"));
    // The played message loses its "new" badge once playback starts (Req 15.5
    // optimistic update feeding the light).
    expect(screen.queryByText("New")).not.toBeInTheDocument();
  });

  it("deletes a message and refreshes the list (Req 15.3)", async () => {
    vi.spyOn(api, "listMessages")
      .mockResolvedValueOnce([message({ id: "m1", fromHome: 10002 })])
      .mockResolvedValueOnce([]);
    const del = vi.spyOn(api, "deleteMessage").mockResolvedValue();

    render(<AnsweringMachinePanel homeNumber={HOME} />);
    fireEvent.click(
      await screen.findByRole("button", { name: /delete message from 10002/i }),
    );

    await waitFor(() => expect(del).toHaveBeenCalledWith(HOME, "m1"));
    expect(await screen.findByText(/no messages yet/i)).toBeInTheDocument();
  });

  it("surfaces a backend rejection on delete as an inline error", async () => {
    vi.spyOn(api, "listMessages").mockResolvedValue([
      message({ id: "m1", fromHome: 10002 }),
    ]);
    vi.spyOn(api, "deleteMessage").mockRejectedValue(
      new ApiError(404, "message not found"),
    );

    render(<AnsweringMachinePanel homeNumber={HOME} />);
    fireEvent.click(
      await screen.findByRole("button", { name: /delete message from 10002/i }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /message not found/i,
    );
  });
});
