import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CreateLoginScreen } from "./CreateLoginScreen";
import { ApiError } from "./lib/api";
import * as api from "./lib/api";

describe("CreateLoginScreen", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("is a login form only: the create button switches screens without creating a home", () => {
    const createSpy = vi.spyOn(api, "createHome");
    const onCreateHome = vi.fn();
    render(
      <CreateLoginScreen onLoggedIn={vi.fn()} onCreateHome={onCreateHome} />,
    );

    // Login fields and "Enter home" are present; no create form fields.
    expect(screen.getByLabelText(/home number/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/house key/i)).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: /enter home/i }),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText(/home name/i)).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /create a home/i }));
    expect(onCreateHome).toHaveBeenCalledTimes(1);
    expect(createSpy).not.toHaveBeenCalled();
  });

  it("logging in hands the home number and name up via onLoggedIn", async () => {
    const loginSpy = vi
      .spyOn(api, "login")
      .mockResolvedValue({ homeNumber: 10001, homeName: "The Addams" });
    const onLoggedIn = vi.fn();
    render(
      <CreateLoginScreen onLoggedIn={onLoggedIn} onCreateHome={vi.fn()} />,
    );

    fireEvent.change(screen.getByLabelText(/home number/i), {
      target: { value: "10001" },
    });
    fireEvent.change(screen.getByLabelText(/house key/i), {
      target: { value: "13A4-B82F" },
    });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));

    await waitFor(() =>
      expect(onLoggedIn).toHaveBeenCalledWith(10001, "The Addams"),
    );
    // The key is normalized (hyphen stripped, uppercased) before sending.
    expect(loginSpy).toHaveBeenCalledWith(10001, "13A4B82F");
  });

  it("surfaces a login failure as an error and does not advance", async () => {
    vi.spyOn(api, "login").mockRejectedValue(
      new ApiError(401, "invalid house key"),
    );
    const onLoggedIn = vi.fn();
    render(
      <CreateLoginScreen onLoggedIn={onLoggedIn} onCreateHome={vi.fn()} />,
    );

    fireEvent.change(screen.getByLabelText(/home number/i), {
      target: { value: "10001" },
    });
    fireEvent.change(screen.getByLabelText(/house key/i), {
      target: { value: "00000000" },
    });
    fireEvent.click(screen.getByRole("button", { name: /enter home/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /invalid house key/i,
    );
    expect(onLoggedIn).not.toHaveBeenCalled();
  });
});
