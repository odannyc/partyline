import type { VoicemailState } from "./lib/voicemailFlow";

/** formatCountdown renders seconds left as m:ss. */
function formatCountdown(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/** The line under the heading for each phase of the flow. */
function detail(state: Exclude<VoicemailState, { phase: "idle" }>): string {
  switch (state.phase) {
    case "greeting":
      return "Playing the greeting\u2026";
    case "beep":
      return "Leave your message after the beep.";
    case "recording":
      return "Recording. Hang up when you\u2019re done.";
    case "uploading":
      return "Sending your message\u2026";
    case "sent":
      return "Message sent";
    case "failed":
      return "Couldn\u2019t send your message";
    case "micUnavailable":
      return "Your microphone is unavailable, so you can\u2019t leave a message. Hang up to end the call.";
  }
}

interface VoicemailPanelProps {
  state: VoicemailState;
}

/**
 * VoicemailPanel shows the caller that they reached an answering machine and
 * are leaving a message (PR-F6): who it is for, and while recording, how long
 * they have left. Renders nothing when no flow is active. Failure states use
 * role="alert" so they are announced; the rest is a polite status.
 */
export function VoicemailPanel({ state }: VoicemailPanelProps) {
  if (state.phase === "idle") {
    return null;
  }
  const isAlert = state.phase === "failed" || state.phase === "micUnavailable";
  return (
    <div
      className={`voicemail-panel voicemail-panel--${state.phase}`}
      role={isAlert ? "alert" : "status"}
      data-testid="voicemail-panel"
      data-voicemail-phase={state.phase}
    >
      <p className="voicemail-panel__title">
        Leaving a message for {state.toHome}
      </p>
      <p className="voicemail-panel__detail">{detail(state)}</p>
      {state.phase === "recording" && (
        // role="timer" is not live by default, so the per-second countdown
        // doesn't flood screen readers; it is still read on demand.
        <p
          className="voicemail-panel__countdown"
          role="timer"
          data-testid="voicemail-countdown"
        >
          {formatCountdown(state.secondsLeft)} left
        </p>
      )}
    </div>
  );
}
