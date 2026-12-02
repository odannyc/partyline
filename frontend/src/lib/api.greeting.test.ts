import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, deleteGreeting, fetchGreeting } from "./api";

type FetchInit = NonNullable<Parameters<typeof fetch>[1]>;

// Loading and resetting a home's greeting (PR-H1). fetch is stubbed; the tests
// assert the request shape and the status handling.
function stubFetch(res: Response) {
  const fetchMock = vi.fn(async () => res);
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("fetchGreeting", () => {
  it("returns the audio and the recorded time on 200", async () => {
    const fetchMock = stubFetch(
      new Response("abc", {
        status: 200,
        headers: {
          "Content-Type": "audio/webm",
          "Last-Modified": "Sat, 31 Oct 2026 21:41:00 GMT",
        },
      }),
    );
    const g = await fetchGreeting(10001);
    expect(g?.audio.size).toBe(3);
    expect(g?.recordedAt).toBe("2026-10-31T21:41:00.000Z");
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/homes/10001/greeting",
      expect.objectContaining({ cache: "no-store" }),
    );
  });

  it("reports no recorded time without a usable Last-Modified", async () => {
    stubFetch(new Response("abc", { status: 200 }));
    await expect(fetchGreeting(10001)).resolves.toMatchObject({
      recordedAt: null,
    });
  });

  it("returns null on 404 (default greeting)", async () => {
    stubFetch(
      new Response(JSON.stringify({ error: "no greeting recorded" }), {
        status: 404,
      }),
    );
    await expect(fetchGreeting(10001)).resolves.toBeNull();
  });

  it("throws ApiError on other failures", async () => {
    stubFetch(
      new Response(JSON.stringify({ error: "not logged in" }), {
        status: 401,
      }),
    );
    const err = await fetchGreeting(10001).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(401);
  });
});

describe("deleteGreeting", () => {
  it("sends DELETE and resolves on 204", async () => {
    const fetchMock = stubFetch(new Response(null, { status: 204 }));
    await deleteGreeting(10001);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [
      string,
      FetchInit,
    ];
    expect(url).toBe("/api/homes/10001/greeting");
    expect(init.method).toBe("DELETE");
  });

  it("throws ApiError carrying the status on failure", async () => {
    stubFetch(
      new Response(JSON.stringify({ error: "could not reset greeting" }), {
        status: 500,
      }),
    );
    await expect(deleteGreeting(10001)).rejects.toMatchObject({
      status: 500,
      message: "could not reset greeting",
    });
  });
});
