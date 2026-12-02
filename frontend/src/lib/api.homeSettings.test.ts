import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, rekeyHome, renameHome } from "./api";

// Home settings (PR-H4). fetch is stubbed; the tests assert the request shape
// and the status handling.
function stubFetch(res: Response) {
  const fetchMock = vi.fn(async () => res);
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("renameHome", () => {
  it("PATCHes the name and returns the stored home", async () => {
    const fetchMock = stubFetch(
      new Response(JSON.stringify({ homeNumber: 10001, homeName: "Smiths" }), {
        status: 200,
      }),
    );
    await expect(renameHome(10001, "Smiths")).resolves.toEqual({
      homeNumber: 10001,
      homeName: "Smiths",
    });
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/homes/10001",
      expect.objectContaining({
        method: "PATCH",
        body: JSON.stringify({ name: "Smiths" }),
      }),
    );
  });

  it("throws an ApiError with the backend message on 400", async () => {
    stubFetch(
      new Response(JSON.stringify({ error: "home name must be 1-50" }), {
        status: 400,
      }),
    );
    await expect(renameHome(10001, "")).rejects.toMatchObject({
      status: 400,
      message: "home name must be 1-50",
    });
  });
});

describe("rekeyHome", () => {
  it("POSTs both keys and resolves on 204", async () => {
    const fetchMock = stubFetch(new Response(null, { status: 204 }));
    await expect(
      rekeyHome(10001, "13A4B82F", "C0FFEE42"),
    ).resolves.toBeUndefined();
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/homes/10001/rekey",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ currentKey: "13A4B82F", newKey: "C0FFEE42" }),
      }),
    );
  });

  it.each([400, 401, 429])("throws an ApiError on %i", async (status) => {
    stubFetch(new Response(JSON.stringify({ error: "nope" }), { status }));
    const err = await rekeyHome(10001, "13A4B82F", "C0FFEE42").catch(
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(status);
  });
});
