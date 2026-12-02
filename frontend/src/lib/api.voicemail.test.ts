import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, fetchVoicemailGreeting, uploadVoicemail } from "./api";

type FetchInit = NonNullable<Parameters<typeof fetch>[1]>;

// The voicemail endpoints are token-authenticated (PR-F6). These tests stub
// fetch and assert the request shape and the status handling.
function stubFetch(res: Response) {
  const fetchMock = vi.fn(async () => res);
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("fetchVoicemailGreeting", () => {
  it("returns the greeting blob on 200", async () => {
    const fetchMock = stubFetch(
      new Response("abc", {
        status: 200,
        headers: { "Content-Type": "audio/webm" },
      }),
    );
    const blob = await fetchVoicemailGreeting("tok-1");
    expect(blob).not.toBeNull();
    expect(blob?.size).toBe(3);
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/voicemail/tok-1/greeting",
      expect.objectContaining({ cache: "no-store" }),
    );
  });

  it("returns null on 404 (no greeting)", async () => {
    stubFetch(
      new Response(JSON.stringify({ error: "no greeting" }), { status: 404 }),
    );
    await expect(fetchVoicemailGreeting("tok-1")).resolves.toBeNull();
  });

  it("throws ApiError on 410", async () => {
    stubFetch(new Response(JSON.stringify({ error: "gone" }), { status: 410 }));
    await expect(fetchVoicemailGreeting("tok-1")).rejects.toMatchObject({
      status: 410,
    });
  });
});

describe("uploadVoicemail", () => {
  it("posts the clip with its type and the duration header", async () => {
    const fetchMock = stubFetch(
      new Response(JSON.stringify({ status: "saved" }), { status: 201 }),
    );
    const clip = new Blob(["voice"], { type: "audio/webm;codecs=opus" });
    await uploadVoicemail("tok-2", clip, 12.345);

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [
      string,
      FetchInit,
    ];
    expect(url).toBe("/api/voicemail/tok-2/message");
    expect(init.method).toBe("POST");
    expect(init.body).toBe(clip);
    expect(init.headers).toEqual({
      "Content-Type": "audio/webm;codecs=opus",
      "X-Voicemail-Duration": "12.35",
    });
  });

  it("omits the duration header for an unusable measurement", async () => {
    const fetchMock = stubFetch(new Response("{}", { status: 201 }));
    await uploadVoicemail("tok", new Blob(["x"], { type: "audio/ogg" }), NaN);
    const init = (fetchMock.mock.calls[0] as unknown as [string, FetchInit])[1];
    expect(init.headers).toEqual({ "Content-Type": "audio/ogg" });
  });

  it("throws ApiError carrying the status on failure", async () => {
    stubFetch(
      new Response(JSON.stringify({ error: "message must be an audio clip" }), {
        status: 415,
      }),
    );
    const err = await uploadVoicemail(
      "tok",
      new Blob(["x"], { type: "text/plain" }),
      1,
    ).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(415);
    expect((err as ApiError).message).toBe("message must be an audio clip");
  });
});
