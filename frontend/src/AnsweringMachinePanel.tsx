import { useCallback, useEffect, useRef, useState } from "react";
import {
  ApiError,
  deleteMessage,
  listMessages,
  playMessageUrl,
  type Message,
} from "./lib/api";
import { formatShortDateTime } from "./lib/format";
import {
  createOneShotSoundPlayer,
  type SoundEvent,
} from "./lib/transitionSounds";

interface AnsweringMachinePanelProps {
  /** The home whose inbox this manages. Every read/mutate is scoped to this
   * home by the backend, so the panel can never touch another home's
   * messages (Req 15.1–15.3). */
  homeNumber: number;
  /**
   * The live message-waiting indicator, driven by the MESSAGE_WAITING
   * WebSocket push the parent tracks. When provided it is the source of truth
   * for the blinking light (Req 15.4, 15.5); when omitted the panel falls back
   * to deriving it from the loaded list (any unplayed message lights it).
   */
  messageWaiting?: boolean;
  /**
   * Plays a synthesized answering-machine cue (the mechanical tape-click on
   * play/delete, and the greeting beep before playback). Injectable so tests
   * drive the sound without real audio; defaults to the Web Audio one-shot
   * player, a guarded no-op when Web Audio is unavailable (jsdom).
   */
  playSound?: (event: SoundEvent) => void;
  /** Changes whenever the inbox should be re-fetched in place (the parent
   * bumps it on each live MESSAGE_WAITING push, PR-G5). The refresh is quiet:
   * the list and any playing message stay on screen while it loads. */
  reloadToken?: number;
  /** True while the outgoing greeting is being recorded, so the tape reels
   * spin for recording as well as playback (PR-G5). */
  recording?: boolean;
  /** True while the outgoing greeting plays back for review, so the reels
   * spin as they do for a message (PR-H1). */
  greetingPlaying?: boolean;
  /** Called with the number of unplayed messages once the inbox has loaded,
   * and again whenever it changes, so the home screen can badge the machine's
   * tab (PR-H5). */
  onUnplayedCountChange?: (count: number) => void;
}

/** What the cassette transport is doing, shown by the reels and the label. */
type TapeState = "playing" | "recording" | "stopped";

const TAPE_LABEL: Record<TapeState, string> = {
  playing: "Playing",
  recording: "Recording",
  stopped: "Stopped",
};

/** The caller line for a message: the calling home, or "Unknown caller". */
function callerText(m: Message): string {
  return m.fromHome !== null ? `From ${m.fromHome}` : "Unknown caller";
}

/** The two-digit counter readout: 00-99, or "--" before the inbox loads. */
function counterDigits(count: number | null): string {
  if (count === null) {
    return "--";
  }
  return String(Math.min(count, 99)).padStart(2, "0");
}

/** The spoken counter state, e.g. "3 messages, 2 new". */
function counterText(total: number, unplayed: number): string {
  return `${total} ${total === 1 ? "message" : "messages"}, ${unplayed} new`;
}

/** One cassette reel: a hub with three spokes inside a ring of wound tape. */
function Reel({ cx }: { cx: number }) {
  return (
    <g className="cassette__reel">
      <circle cx={cx} cy={30} r={17} className="cassette__tape-pack" />
      <circle cx={cx} cy={30} r={9} className="cassette__hub" />
      {[0, 120, 240].map((deg) => (
        <rect
          key={deg}
          x={cx - 1.5}
          y={21}
          width={3}
          height={6}
          className="cassette__spoke"
          transform={`rotate(${deg} ${cx} 30)`}
        />
      ))}
    </g>
  );
}

/**
 * AnsweringMachinePanel is the household answering-machine inbox, drawn as the
 * tape deck of the tabletop machine (PR-G5): a cassette window whose reels turn
 * while a message plays or a greeting records, the message-waiting lamp, a
 * two-digit message counter, and the list of recorded messages (who called and
 * when) with per-message play and delete. Any present member can manage the
 * inbox (Req 15.1–15.3).
 *
 * Playing a message streams its recorded audio from the backend, which marks it
 * played and recomputes the message-waiting indicator so the light clears once
 * the last unplayed message has been heard (Req 15.5). Deleting a message
 * removes it and likewise recomputes the indicator. The blinking light reflects
 * whether any unplayed message remains (Req 15.4): it prefers the live
 * MESSAGE_WAITING push when the parent supplies it, and otherwise derives from
 * the loaded list.
 *
 * Validates: Requirements 15.1 (list), 15.2 (play), 15.3 (delete),
 * 15.4 (light set while unplayed remain), 15.5 (light clears when none remain).
 */
export function AnsweringMachinePanel({
  homeNumber,
  messageWaiting,
  playSound,
  reloadToken,
  recording = false,
  greetingPlaying = false,
  onUnplayedCountChange,
}: AnsweringMachinePanelProps) {
  const [messages, setMessages] = useState<Message[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [playingId, setPlayingId] = useState<string | null>(null);
  // True while the playing message's audio is paused from its controls, so
  // the reels stop with the tape.
  const [paused, setPaused] = useState(false);
  // One sound player for the panel's lifetime so the tape-click / beep cues
  // reuse a single AudioContext.
  const playSoundRef = useRef(playSound ?? createOneShotSoundPlayer());

  // Play a machine cue — the tape click on play/delete and the greeting beep
  // before playback.
  const playCue = useCallback((event: SoundEvent) => {
    playSoundRef.current(event);
  }, []);

  const refresh = useCallback(async () => {
    try {
      setMessages(await listMessages(homeNumber));
    } catch (err) {
      setError(
        err instanceof ApiError ? err.message : "could not load messages",
      );
    } finally {
      setLoading(false);
    }
  }, [homeNumber]);

  useEffect(() => {
    setLoading(true);
    setError(null);
    void refresh();
  }, [refresh]);

  // A live push changed the inbox: re-fetch quietly. The ref skips the first
  // run so the mount load above is not doubled.
  const lastReloadRef = useRef(reloadToken);
  useEffect(() => {
    if (lastReloadRef.current === reloadToken) {
      return;
    }
    lastReloadRef.current = reloadToken;
    void refresh();
  }, [reloadToken, refresh]);

  // Prefer the live indicator from the server; otherwise derive it from the
  // loaded list so the light still reflects "any unplayed message remains".
  const unplayedCount = messages.filter((m) => !m.played).length;
  const anyUnplayed = unplayedCount > 0;
  const waiting = messageWaiting ?? anyUnplayed;

  // Report the unplayed count once the inbox has loaded and on each change.
  // The latest callback is read from a ref so a new closure from the parent
  // does not re-report an unchanged count.
  const onCountRef = useRef(onUnplayedCountChange);
  onCountRef.current = onUnplayedCountChange;
  useEffect(() => {
    if (!loading) {
      onCountRef.current?.(unplayedCount);
    }
  }, [loading, unplayedCount]);

  const tape: TapeState = recording
    ? "recording"
    : greetingPlaying || (playingId !== null && !paused)
      ? "playing"
      : "stopped";

  const play = useCallback(
    (m: Message) => {
      setError(null);
      // The mechanical tape-click as playback engages, then the greeting beep.
      playCue("TAPE_CLICK");
      playCue("MACHINE_BEEP");
      // Starting playback marks the message played server-side; optimistically
      // reflect that locally and refresh so the message-waiting light tracks
      // the new unplayed count (Req 15.5).
      setPlayingId(m.id);
      setPaused(false);
      setMessages((prev) =>
        prev.map((x) => (x.id === m.id ? { ...x, played: true } : x)),
      );
    },
    [playCue],
  );

  const remove = useCallback(
    async (m: Message) => {
      setError(null);
      // The tape ejecting/erasing: a short mechanical click.
      playCue("TAPE_CLICK");
      try {
        await deleteMessage(homeNumber, m.id);
        if (playingId === m.id) {
          setPlayingId(null);
        }
        await refresh();
      } catch (err) {
        setError(
          err instanceof ApiError ? err.message : "could not delete message",
        );
      }
    },
    [homeNumber, playingId, refresh, playCue],
  );

  return (
    <section
      aria-labelledby="answering-machine-messages-heading"
      className="answering-machine-panel"
    >
      <h3
        id="answering-machine-messages-heading"
        className="answering-machine__heading"
      >
        Messages
      </h3>

      {/* The tape deck: the cassette window, whose reels turn while a message
          plays or a greeting records, beside the message lamp and counter. */}
      <div className="answering-machine__deck">
        <div
          className={`cassette cassette--${tape}`}
          data-testid="cassette"
          data-tape={tape}
        >
          <svg
            className="cassette__window"
            viewBox="0 0 120 60"
            aria-hidden="true"
            focusable="false"
          >
            <rect
              x={1}
              y={1}
              width={118}
              height={58}
              rx={6}
              className="cassette__shell"
            />
            <rect
              x={12}
              y={10}
              width={96}
              height={40}
              rx={4}
              className="cassette__glass"
            />
            {/* The tape running between the reels across the head. */}
            <path d="M30 47 L44 54 H76 L90 47" className="cassette__tape" />
            <Reel cx={30} />
            <Reel cx={90} />
          </svg>
          <span className="cassette__label">{TAPE_LABEL[tape]}</span>
        </div>

        <div className="answering-machine__indicators">
          <span
            className={`answering-machine__light${
              waiting ? " answering-machine__light--on" : ""
            }`}
            role="status"
            aria-label={
              waiting ? "You have messages waiting" : "No messages waiting"
            }
            data-waiting={waiting}
          >
            {waiting ? "Messages waiting" : "No messages"}
          </span>
          <span
            className="answering-machine__counter"
            role="status"
            aria-label={
              loading
                ? "Message count loading"
                : counterText(messages.length, unplayedCount)
            }
            data-count={loading ? "" : messages.length}
          >
            <span aria-hidden="true">
              {counterDigits(loading ? null : messages.length)
                .split("")
                .map((digit, i) => (
                  <span key={i} className="answering-machine__digit">
                    {digit}
                  </span>
                ))}
            </span>
          </span>
        </div>
      </div>

      {error && (
        <p className="answering-machine__error" role="alert">
          {error}
        </p>
      )}

      {loading ? (
        <p className="answering-machine__empty" role="status">
          Loading messages&hellip;
        </p>
      ) : messages.length === 0 ? (
        <p className="answering-machine__empty" role="status">
          No messages yet.
        </p>
      ) : (
        <ul className="answering-machine__list">
          {messages.map((m, i) => (
            <li
              key={m.id}
              className={`answering-machine__message${
                m.played ? "" : " answering-machine__message--new"
              }`}
            >
              <span className="answering-machine__index" aria-hidden="true">
                {counterDigits(i + 1)}
              </span>
              <span className="answering-machine__caller">
                <span className="answering-machine__from">{callerText(m)}</span>
                <time
                  className="answering-machine__when"
                  dateTime={m.createdAt}
                >
                  {formatShortDateTime(m.createdAt)}
                </time>
              </span>
              {!m.played && (
                <span className="answering-machine__badge">New</span>
              )}
              <span className="answering-machine__actions">
                <button
                  type="button"
                  className="answering-machine__play machine-key machine-key--play"
                  onClick={() => play(m)}
                  aria-label={`Play message from ${
                    m.fromHome !== null ? m.fromHome : "unknown caller"
                  }`}
                >
                  Play
                </button>
                <button
                  type="button"
                  className="answering-machine__delete machine-key machine-key--erase"
                  onClick={() => void remove(m)}
                  aria-label={`Delete message from ${
                    m.fromHome !== null ? m.fromHome : "unknown caller"
                  }`}
                >
                  Delete
                </button>
              </span>
              {playingId === m.id && (
                <audio
                  className="answering-machine__player"
                  controls
                  autoPlay
                  src={playMessageUrl(homeNumber, m.id)}
                  aria-label="Message playback"
                  onPlay={() => setPaused(false)}
                  onPause={() => setPaused(true)}
                  onEnded={() => setPlayingId(null)}
                />
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
