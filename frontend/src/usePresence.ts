import { useCallback, useEffect, useRef, useState } from "react";
import { callStateReducer, INITIAL_CALL_STATE } from "./lib/callStateReducer";
import { connectPresence, type PresenceClient } from "./lib/presenceClient";
import {
  audioErrorKind,
  createLiveKitRoomClient,
  type AudioErrorKind,
  type LiveKitRoomClient,
} from "./lib/liveKitRoom";
import type {
  CallStateValue,
  MachineAnsweredMsg,
  MemberView,
  ServerMsg,
} from "./lib/wsMessages";

/** Callbacks the caller wires to react to inbound call signaling that has no
 * natural resting place in state — today: ringing the mechanical bell on RING
 * and silencing it on STOP_RING. These fire from the live socket so the UI can
 * drive imperative effects (the bell) without the hook owning them. */
export interface PresenceSignalHandlers {
  /** An inbound call is ringing this home. fromHome is the caller's home and
   * fromName its name for caller ID ("" when unnamed, PR-G7). */
  onRing?: (fromHome: number, fromName: string) => void;
  /** The ring should stop (answered, or the caller hung up during ring). */
  onStopRing?: () => void;
  /** This home's phonebook changed (a contact was added, edited, or deleted by
   * any member). The caller re-fetches the home's contacts via REST on receipt
   * so every present member's phonebook stays in sync live (PR-D4). The socket
   * is per-home, so no home argument is needed. */
  onPhonebookChanged?: () => void;
  /** The callee's answering machine picked up this member's call (PR-F6).
   * The caller runs the leave-a-message flow with the voicemail token. The
   * backend sends it only to the dialing member's connection. */
  onMachineAnswered?: (msg: MachineAnsweredMsg) => void;
  /** This home's answering-machine message-waiting indicator changed (a
   * message was left, played, or deleted). The caller drives the machine's
   * lamp from it and re-fetches the inbox (PR-G5, Req 15.4, 15.5). */
  onMessageWaiting?: (waiting: boolean) => void;
  /** A member renamed this home (PR-H4); homeName is the new display name.
   * The caller updates the header. */
  onHomeUpdated?: (homeName: string) => void;
  /** This browser's login session was revoked (PR-H4: the house key was
   * changed from another browser). The backend closes the socket next; the
   * caller drops the local identity and returns to the login screen. */
  onSessionRevoked?: (reason: string) => void;
}

/** What usePresence returns: the live "who's home" roster, the current call
 * state and "who's on the line" roster (both driven by the backend's
 * CALL_STATE / ON_THE_LINE pushes), and outbound call intents. */
export interface PresenceState {
  whosHome: MemberView[];
  callState: CallStateValue;
  onTheLine: MemberView[];
  /** Dial a target home (Req 6.4 / 8.1): sends a DIAL intent over the socket. */
  dial: (targetHome: number) => void;
  /** Answer/join the call ringing or active on this home (Req 8.3 / 8.4). */
  pickup: () => void;
  /** Leave the call on this home. */
  hangup: () => void;
  /** True while the browser's autoplay policy blocks call audio (PR-E2). The
   * UI shows a "Click to enable call audio" prompt that calls enableAudio. */
  audioBlocked: boolean;
  /** Resume blocked call audio. Call from a user gesture (a click). */
  enableAudio: () => void;
  /** Why call audio failed on the last join, or null (PR-E4). "connect": the
   * LiveKit room could not be joined. "microphone": the room joined (the
   * member can hear) but the mic could not be published. Cleared when the line
   * leaves Active, on a later successful join, and on identity change. */
  audioError: AudioErrorKind | null;
}

/** Callbacks usePresence hands the LiveKit room-client factory so the client
 * can report room-level audio state back into the hook. */
export interface RoomClientCallbacks {
  /** The browser blocked (true) or allowed (false) call audio playback. */
  onAudioPlaybackBlocked: (blocked: boolean) => void;
}

/**
 * usePresence opens the WebSocket for a (home, member) for the lifetime of the
 * component. It heartbeats to keep the member present, returns the live "who's
 * home" roster, and now also carries call signaling off the same socket: it
 * tracks the home's call state and "who's on the line" roster from the
 * backend's CALL_STATE / ON_THE_LINE pushes, invokes the RING/STOP_RING signal
 * handlers (so the caller can ring the mechanical bell), and exposes dial /
 * pickup / hangup intents. The connection is torn down on unmount or when the
 * identity changes, so switching homes/members never leaks a stale session.
 */
export function usePresence(
  homeNumber: number,
  memberId: string,
  signals: PresenceSignalHandlers = {},
  /** Factory for the LiveKit room client the hook joins on JOIN_ROOM and leaves
   * when the line is no longer Active. Injectable so tests drive the audio
   * orchestration without touching WebRTC; defaults to the browser client. */
  createRoomClient: (callbacks: RoomClientCallbacks) => LiveKitRoomClient = (
    callbacks,
  ) =>
    createLiveKitRoomClient({
      onAudioPlaybackBlocked: callbacks.onAudioPlaybackBlocked,
    }),
): PresenceState {
  const [whosHome, setWhosHome] = useState<MemberView[]>([]);
  const [callState, setCallState] =
    useState<CallStateValue>(INITIAL_CALL_STATE);
  const [onTheLine, setOnTheLine] = useState<MemberView[]>([]);
  const [audioBlocked, setAudioBlocked] = useState(false);
  const [audioError, setAudioError] = useState<AudioErrorKind | null>(null);
  const clientRef = useRef<PresenceClient | null>(null);
  // The live LiveKit session for this home. Held for the identity's lifetime so
  // a JOIN_ROOM joins it and leaving Active (or unmount) tears it down.
  const roomRef = useRef<LiveKitRoomClient | null>(null);

  // Keep the latest signal handlers in a ref so the socket effect doesn't need
  // to re-run (and reconnect) every time the caller passes new closures.
  const signalsRef = useRef(signals);
  signalsRef.current = signals;

  // Likewise keep the room-client factory in a ref: callers (and the default
  // param) pass a fresh closure every render, so depending on it directly would
  // reconnect the socket on each render. The effect reads the latest factory
  // without listing it as a dependency.
  const createRoomClientRef = useRef(createRoomClient);
  createRoomClientRef.current = createRoomClient;

  useEffect(() => {
    // Reset per-identity state so a stale roster/call-state from the prior home
    // never lingers before the first push arrives.
    setWhosHome([]);
    setCallState(INITIAL_CALL_STATE);
    setOnTheLine([]);
    setAudioBlocked(false);
    setAudioError(null);

    // Ignore audio-state reports that arrive after this identity's effect was
    // torn down (a late event from the room being left).
    let disposed = false;
    const room = createRoomClientRef.current({
      onAudioPlaybackBlocked: (blocked) => {
        if (!disposed) {
          setAudioBlocked(blocked);
        }
      },
    });
    roomRef.current = room;
    // Track the last call state outside React state so the Active->not-Active
    // edge (which triggers leaving the room) is computed once per message,
    // without a side effect inside the setState updater.
    let lastCallState: CallStateValue = INITIAL_CALL_STATE;
    // Bumped on every join and leave so a join that settles after the member
    // already left (or re-joined) cannot set a stale audio error.
    let joinGeneration = 0;

    const handleMessage = (msg: ServerMsg) => {
      // The call state is derived through the pure reducer so the tracked value
      // only ever follows the backend's machine and stays one of the five valid
      // states (Req 8.1, 8.4). The reducer ignores non-CALL_STATE events, so we
      // still handle the roster and bell side effects explicitly here.
      const nextCallState = callStateReducer(lastCallState, msg);
      // When the line stops being Active (last-out hangup -> Idle, or a
      // competing dial -> Busy), drop out of the LiveKit room so the mic is
      // unpublished and remote audio stops.
      if (lastCallState === "Active" && nextCallState !== "Active") {
        joinGeneration += 1;
        void room.leave().catch(() => undefined);
        // No room: no blocked call audio to enable, no audio error to show.
        setAudioBlocked(false);
        setAudioError(null);
      }
      lastCallState = nextCallState;
      setCallState(nextCallState);

      switch (msg.type) {
        case "WHOS_HOME":
          // Delivered via onWhosHome too; ignore here to avoid double work.
          break;
        case "ON_THE_LINE":
          setOnTheLine(msg.members);
          break;
        case "RING":
          signalsRef.current.onRing?.(msg.fromHome, msg.fromName ?? "");
          break;
        case "STOP_RING":
          signalsRef.current.onStopRing?.();
          break;
        case "PHONEBOOK_CHANGED":
          // A contact changed for this (per-home) socket: let the caller
          // re-fetch the home's contacts over REST (PR-D4).
          signalsRef.current.onPhonebookChanged?.();
          break;
        case "MACHINE_ANSWERED":
          // The callee's machine answered this member's call: hand the offer
          // to the caller's voicemail flow (PR-F6).
          signalsRef.current.onMachineAnswered?.(msg);
          break;
        case "MESSAGE_WAITING":
          // The inbox changed: hand the indicator to the answering machine
          // so its lamp and message list stay live (PR-G5).
          signalsRef.current.onMessageWaiting?.(msg.waiting);
          break;
        case "HOME_UPDATED":
          signalsRef.current.onHomeUpdated?.(msg.homeName);
          break;
        case "SESSION_REVOKED":
          signalsRef.current.onSessionRevoked?.(msg.reason);
          break;
        case "JOIN_ROOM":
          // The backend admitted this browser: join the home's LiveKit room on
          // the LiveKit URL the backend sent (PR-F4) and publish the mic so
          // real audio flows while the call is Active (Req 9.4). A party-line re-admit for the same room is a no-op.
          // The outcome is recorded (PR-E4): a success clears any earlier
          // audio error, a failure surfaces as "connect" or "microphone".
          joinGeneration += 1;
          {
            const generation = joinGeneration;
            const settle = (error: AudioErrorKind | null) => {
              if (!disposed && generation === joinGeneration) {
                setAudioError(error);
              }
            };
            void room.join(msg.room, msg.token, msg.url).then(
              () => settle(null),
              (err: unknown) => settle(audioErrorKind(err)),
            );
          }
          break;
      }
    };

    const client = connectPresence({
      homeNumber,
      memberId,
      onWhosHome: setWhosHome,
      onServerMessage: handleMessage,
    });
    clientRef.current = client;
    return () => {
      disposed = true;
      client.close();
      clientRef.current = null;
      // Leave any live room so switching identity / unmounting never strands an
      // open LiveKit session or a published mic.
      void room.leave().catch(() => undefined);
      roomRef.current = null;
    };
  }, [homeNumber, memberId]);

  const dial = useCallback((targetHome: number) => {
    clientRef.current?.send({ type: "DIAL", targetHome });
  }, []);
  const pickup = useCallback(() => {
    clientRef.current?.send({ type: "PICKUP" });
  }, []);
  const hangup = useCallback(() => {
    clientRef.current?.send({ type: "HANGUP" });
  }, []);
  const enableAudio = useCallback(() => {
    // A rejected startAudio leaves playback blocked; the prompt stays up so the
    // member can try again.
    void roomRef.current?.startAudio().catch(() => undefined);
  }, []);

  return {
    whosHome,
    callState,
    onTheLine,
    dial,
    pickup,
    hangup,
    audioBlocked,
    enableAudio,
    audioError,
  };
}
