import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, saveGreeting, type Greeting } from "./lib/api";
import { formatShortDateTime } from "./lib/format";
import {
  DEFAULT_VOICEMAIL_PROMPT,
  type PlaybackHandle,
} from "./lib/voicemailFlow";
import { playBrowserClip, speakBrowserPrompt } from "./lib/voicemailMedia";
import { useGreeting } from "./useGreeting";

/** The recorder moves through a small set of UI phases. Keeping them explicit
 * (rather than a tangle of booleans) means the render and the tests reason
 * about one value:
 *  - idle:      nothing recorded yet; the member can start recording
 *  - recording: capturing audio from the mic
 *  - preview:   a take exists and can be previewed before saving (Req 13.1)
 *  - saving:    the previewed take is uploading
 */
type Phase = "idle" | "recording" | "preview" | "saving";

interface GreetingRecorderProps {
  /** The home whose single greeting this records. Saving replaces the home's
   * previous greeting (the backend keeps exactly one active greeting). */
  homeNumber: number;
  /** Called after a greeting is successfully saved, with the stored metadata,
   * so a parent (the answering-machine panel) can refresh. */
  onSaved?: (greeting: Greeting) => void;
  /** Called with true when recording starts and false when it ends, so the
   * answering machine can spin its tape reels while the mic is live (PR-G5). */
  onRecordingChange?: (recording: boolean) => void;
  /** Called with true while the current greeting plays back for review and
   * false when it stops, so the reels spin during playback (PR-H1). */
  onPlayingChange?: (playing: boolean) => void;
  /** Plays a custom greeting clip. Defaults to the same browser player the
   * caller's voicemail flow uses; injectable for tests. */
  playClip?: (clip: Blob) => PlaybackHandle;
  /** Speaks the default prompt, or returns null without speech support.
   * Defaults to the voicemail flow's speech path; injectable for tests. */
  speak?: (text: string) => PlaybackHandle | null;
}

/**
 * GreetingRecorder is the answering machine's outgoing-greeting section. It
 * always shows the home's current greeting, loaded from the server so it
 * survives a refresh (PR-H1): "Custom greeting" with when it was recorded, or
 * "Default greeting" with the prompt callers hear. The member can play it
 * exactly as a caller hears it (the recording, or the default prompt through
 * the same speech path as the voicemail flow), switch a custom greeting back
 * to the default, or record a new one.
 *
 * Recording uses the browser MediaRecorder, lets the member PREVIEW the take
 * before saving (Req 13.1), and uploads the accepted clip to the backend,
 * which stores it as the home's single active greeting, replacing any
 * previous one (Req 13.2, 13.3). A take the backend rejects on type/size
 * validation (Req 13.4) surfaces as an inline error and the member can
 * re-record.
 *
 * The recorder holds the live MediaRecorder and its captured chunks in refs so
 * re-renders never drop an in-flight recording, and it revokes the preview
 * object URL on cleanup so a discarded take does not leak.
 *
 * Validates: Requirements 13.1 (preview before save), 13.2/13.3 (save replaces
 * the single greeting), 13.4 (reject an invalid upload, surfaced inline),
 * PR-H1 (current greeting always visible, playable, resettable).
 */
export function GreetingRecorder({
  homeNumber,
  onSaved,
  onRecordingChange,
  onPlayingChange,
  playClip = playBrowserClip,
  speak = speakBrowserPrompt,
}: GreetingRecorderProps) {
  const [phase, setPhase] = useState<Phase>("idle");
  const [error, setError] = useState<string | null>(null);
  const [previewUrl, setPreviewUrl] = useState<string | null>(null);
  const {
    greeting,
    error: loadError,
    resetting,
    reload,
    resetToDefault,
  } = useGreeting(homeNumber);

  // Playback of the current greeting for review. The live handle is kept in a
  // ref so Stop, a new recording, and unmount can all halt it.
  const [playing, setPlaying] = useState(false);
  const playbackRef = useRef<PlaybackHandle | null>(null);
  const onPlayingChangeRef = useRef(onPlayingChange);
  onPlayingChangeRef.current = onPlayingChange;
  useEffect(() => {
    onPlayingChangeRef.current?.(playing);
  }, [playing]);

  const stopPlayback = useCallback(() => {
    const handle = playbackRef.current;
    playbackRef.current = null;
    handle?.stop();
    setPlaying(false);
  }, []);

  // Stop any review playback when the section goes away.
  useEffect(() => {
    return () => {
      playbackRef.current?.stop();
      playbackRef.current = null;
    };
  }, []);

  const playCurrent = useCallback(() => {
    if (greeting === undefined) {
      return;
    }
    stopPlayback();
    setError(null);
    let handle: PlaybackHandle | null;
    try {
      handle = greeting
        ? playClip(greeting.audio)
        : speak(DEFAULT_VOICEMAIL_PROMPT);
    } catch {
      handle = null;
    }
    if (!handle) {
      setError(
        greeting
          ? "could not play the greeting"
          : "this browser can't speak the default greeting",
      );
      return;
    }
    const started = handle;
    playbackRef.current = started;
    setPlaying(true);
    started.done
      .catch(() => {
        if (playbackRef.current === started) {
          setError("could not play the greeting");
        }
      })
      .finally(() => {
        if (playbackRef.current === started) {
          playbackRef.current = null;
          setPlaying(false);
        }
      });
  }, [greeting, playClip, speak, stopPlayback]);

  const switchToDefault = useCallback(async () => {
    stopPlayback();
    setError(null);
    await resetToDefault();
  }, [resetToDefault, stopPlayback]);

  // Report whether the mic is recording. The latest callback is kept in a ref
  // so a parent passing a fresh closure each render doesn't re-fire it.
  const onRecordingChangeRef = useRef(onRecordingChange);
  onRecordingChangeRef.current = onRecordingChange;
  const recording = phase === "recording";
  useEffect(() => {
    onRecordingChangeRef.current?.(recording);
  }, [recording]);

  const recorderRef = useRef<MediaRecorder | null>(null);
  const chunksRef = useRef<Blob[]>([]);
  const takeRef = useRef<Blob | null>(null);
  const streamRef = useRef<MediaStream | null>(null);

  // Revoke a previous preview URL whenever it changes or the component
  // unmounts so a discarded take's object URL does not leak.
  useEffect(() => {
    return () => {
      if (previewUrl) {
        URL.revokeObjectURL(previewUrl);
      }
    };
  }, [previewUrl]);

  // Stop every live mic track; called when a recording ends or is discarded so
  // the browser's recording indicator clears.
  const stopStream = useCallback(() => {
    streamRef.current?.getTracks().forEach((t) => t.stop());
    streamRef.current = null;
  }, []);

  const start = useCallback(async () => {
    stopPlayback();
    setError(null);
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      streamRef.current = stream;
      chunksRef.current = [];

      const recorder = new MediaRecorder(stream);
      recorderRef.current = recorder;

      recorder.ondataavailable = (e: BlobEvent) => {
        if (e.data && e.data.size > 0) {
          chunksRef.current.push(e.data);
        }
      };
      recorder.onstop = () => {
        const type = recorder.mimeType || chunksRef.current[0]?.type || "";
        const take = new Blob(chunksRef.current, { type });
        takeRef.current = take;
        stopStream();
        setPreviewUrl((prev) => {
          if (prev) {
            URL.revokeObjectURL(prev);
          }
          return URL.createObjectURL(take);
        });
        setPhase("preview");
      };

      recorder.start();
      setPhase("recording");
    } catch {
      setError("could not access the microphone");
      setPhase("idle");
    }
  }, [stopStream, stopPlayback]);

  const stop = useCallback(() => {
    recorderRef.current?.stop();
  }, []);

  const discard = useCallback(() => {
    takeRef.current = null;
    setPreviewUrl((prev) => {
      if (prev) {
        URL.revokeObjectURL(prev);
      }
      return null;
    });
    setError(null);
    setPhase("idle");
  }, []);

  const save = useCallback(async () => {
    const take = takeRef.current;
    if (!take) {
      return;
    }
    setPhase("saving");
    setError(null);
    try {
      const saved = await saveGreeting(homeNumber, take);
      onSaved?.(saved);
      // Clear the previewed take after a successful save and return to idle,
      // then re-load so the section shows the newly stored greeting.
      discard();
      void reload();
    } catch (err) {
      setError(
        err instanceof ApiError ? err.message : "could not save greeting",
      );
      // Keep the take so the member can retry the save from preview.
      setPhase("preview");
    }
  }, [homeNumber, onSaved, discard, reload]);

  const shownError = error ?? loadError;

  return (
    <section aria-labelledby="greeting-heading" className="greeting-recorder">
      <h3 id="greeting-heading">Outgoing greeting</h3>

      {phase === "idle" && (
        <div className="greeting-current">
          {greeting === undefined ? (
            !loadError && (
              <p role="status" className="greeting-status">
                Checking the greeting&hellip;
              </p>
            )
          ) : greeting ? (
            <p className="greeting-summary">
              <span className="greeting-kind">Custom greeting</span>
              {greeting.recordedAt && (
                <span className="greeting-detail">
                  Recorded{" "}
                  <time dateTime={greeting.recordedAt}>
                    {formatShortDateTime(greeting.recordedAt)}
                  </time>
                </span>
              )}
            </p>
          ) : (
            <p className="greeting-summary">
              <span className="greeting-kind">Default greeting</span>
              <span className="greeting-detail greeting-detail--prompt">
                &ldquo;{DEFAULT_VOICEMAIL_PROMPT}&rdquo;
              </span>
            </p>
          )}
          <div className="greeting-current__actions">
            {playing ? (
              <button
                type="button"
                className="greeting-play machine-key"
                onClick={stopPlayback}
                aria-label="Stop greeting"
              >
                Stop
              </button>
            ) : (
              <button
                type="button"
                className="greeting-play machine-key machine-key--play"
                onClick={playCurrent}
                disabled={greeting === undefined}
                aria-label="Play greeting"
              >
                Play
              </button>
            )}
            <button
              type="button"
              className="greeting-record machine-key machine-key--record"
              onClick={() => void start()}
            >
              Record greeting
            </button>
            {greeting && (
              <button
                type="button"
                className="greeting-default machine-key machine-key--erase"
                onClick={() => void switchToDefault()}
                disabled={resetting}
              >
                Use default
              </button>
            )}
          </div>
        </div>
      )}

      {phase === "recording" && (
        <div className="greeting-recording">
          <p role="status" className="greeting-status">
            Recording&hellip;
          </p>
          <button
            type="button"
            className="greeting-stop machine-key"
            onClick={stop}
          >
            Stop
          </button>
        </div>
      )}

      {phase === "preview" && (
        <div className="greeting-preview">
          <p role="status" className="greeting-status">
            Preview your greeting
          </p>
          {previewUrl && (
            <audio
              className="greeting-player"
              controls
              src={previewUrl}
              aria-label="Greeting preview"
            />
          )}
          <div className="greeting-preview__actions">
            <button
              type="button"
              className="greeting-save machine-key machine-key--play"
              onClick={() => void save()}
            >
              Save greeting
            </button>
            <button
              type="button"
              className="greeting-rerecord machine-key"
              onClick={discard}
            >
              Re-record
            </button>
          </div>
        </div>
      )}

      {phase === "saving" && (
        <p role="status" className="greeting-status">
          Saving&hellip;
        </p>
      )}

      {shownError && (
        <p className="greeting-error" role="alert">
          {shownError}
        </p>
      )}
    </section>
  );
}
