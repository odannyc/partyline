/**
 * Browser implementations of the voicemail flow's media seams (PR-F6): the
 * MediaRecorder-backed mic recorder, greeting clip playback, and the spoken
 * default prompt. Each is a thin wrapper so the flow itself stays testable
 * with fakes; the recorder takes its browser globals as an injectable env.
 */
import type { PlaybackHandle, VoicemailRecorder } from "./voicemailFlow";

/** Recorder MIME types in order of preference. The backend accepts webm, ogg,
 * and mp4 containers (codec parameters allowed). */
export const VOICEMAIL_MIME_PREFERENCE: readonly string[] = [
  "audio/webm;codecs=opus",
  "audio/webm",
  "audio/ogg",
  "audio/mp4",
];

/** pickRecorderMimeType returns the first preferred type the browser can
 * record, or undefined to let MediaRecorder use its default. */
export function pickRecorderMimeType(
  isTypeSupported: (type: string) => boolean,
): string | undefined {
  for (const type of VOICEMAIL_MIME_PREFERENCE) {
    try {
      if (isTypeSupported(type)) {
        return type;
      }
    } catch {
      // A throwing probe means "not supported"; try the next type.
    }
  }
  return undefined;
}

/** The browser globals the recorder needs. */
export interface RecorderEnv {
  getUserMedia?: (
    constraints: Parameters<MediaDevices["getUserMedia"]>[0],
  ) => Promise<MediaStream>;
  MediaRecorder?: typeof MediaRecorder;
}

/** Reads the real browser globals, tolerating their absence. */
export function browserRecorderEnv(): RecorderEnv {
  const media =
    typeof navigator !== "undefined" ? navigator.mediaDevices : undefined;
  return {
    getUserMedia:
      typeof media?.getUserMedia === "function"
        ? (c) => media.getUserMedia(c)
        : undefined,
    MediaRecorder:
      typeof MediaRecorder !== "undefined" ? MediaRecorder : undefined,
  };
}

/** Timeslice for MediaRecorder.start, so data is collected as it records. */
const TIMESLICE_MS = 1000;

/**
 * createBrowserRecorder opens the mic and wraps a MediaRecorder for it,
 * preferring VOICEMAIL_MIME_PREFERENCE. The clip from stop() is typed with the
 * recorder's actual mimeType. release() stops the mic tracks (and the recorder
 * if it is still running); it is idempotent. If building the recorder fails
 * the mic is released before the error propagates.
 */
export async function createBrowserRecorder(
  env: RecorderEnv = browserRecorderEnv(),
): Promise<VoicemailRecorder> {
  const { getUserMedia, MediaRecorder: Recorder } = env;
  if (!getUserMedia || !Recorder) {
    throw new Error("recording is not supported in this browser");
  }
  const stream = await getUserMedia({ audio: true });
  let released = false;
  const stopTracks = () => {
    if (released) {
      return;
    }
    released = true;
    stream.getTracks().forEach((t) => t.stop());
  };

  let recorder: MediaRecorder;
  const chosen = pickRecorderMimeType((t) =>
    typeof Recorder.isTypeSupported === "function"
      ? Recorder.isTypeSupported(t)
      : false,
  );
  try {
    recorder = chosen
      ? new Recorder(stream, { mimeType: chosen })
      : new Recorder(stream);
  } catch (err) {
    stopTracks();
    throw err;
  }

  const chunks: Blob[] = [];
  recorder.ondataavailable = (e: BlobEvent) => {
    if (e.data && e.data.size > 0) {
      chunks.push(e.data);
    }
  };
  const actualType = () => recorder.mimeType || chosen || chunks[0]?.type || "";

  return {
    get mimeType() {
      return actualType();
    },
    start: () => recorder.start(TIMESLICE_MS),
    stop: () =>
      new Promise<Blob>((resolve) => {
        const finish = () => resolve(new Blob(chunks, { type: actualType() }));
        if (recorder.state === "inactive") {
          finish();
          return;
        }
        recorder.onstop = finish;
        recorder.stop();
      }),
    release: () => {
      if (recorder.state !== "inactive") {
        try {
          recorder.stop();
        } catch {
          // Already stopping; the tracks are stopped below either way.
        }
      }
      stopTracks();
    },
  };
}

/** playBrowserClip plays a fetched greeting through an Audio element. `done`
 * resolves on `ended` (or when stopped) and rejects when the clip can't play
 * (decode error, autoplay refusal). The object URL is always revoked. */
export function playBrowserClip(clip: Blob): PlaybackHandle {
  const url = URL.createObjectURL(clip);
  const audio = new Audio(url);
  let settle: (ok: boolean) => void = () => undefined;
  const done = new Promise<void>((resolve, reject) => {
    let settled = false;
    settle = (ok) => {
      if (settled) {
        return;
      }
      settled = true;
      URL.revokeObjectURL(url);
      if (ok) {
        resolve();
      } else {
        reject(new Error("greeting playback failed"));
      }
    };
  });
  audio.onended = () => settle(true);
  audio.onerror = () => settle(false);
  try {
    void Promise.resolve(audio.play()).catch(() => settle(false));
  } catch {
    settle(false);
  }
  return {
    done,
    stop: () => {
      audio.pause();
      settle(true);
    },
  };
}

/** speakBrowserPrompt speaks text with speechSynthesis, or returns null when
 * the browser has none (the flow then goes straight to the beep). */
export function speakBrowserPrompt(text: string): PlaybackHandle | null {
  const synth =
    typeof window !== "undefined" ? window.speechSynthesis : undefined;
  if (!synth || typeof SpeechSynthesisUtterance === "undefined") {
    return null;
  }
  const utterance = new SpeechSynthesisUtterance(text);
  const done = new Promise<void>((resolve) => {
    utterance.onend = () => resolve();
    utterance.onerror = () => resolve();
  });
  try {
    synth.cancel();
    synth.speak(utterance);
  } catch {
    return null;
  }
  return { done, stop: () => synth.cancel() };
}
