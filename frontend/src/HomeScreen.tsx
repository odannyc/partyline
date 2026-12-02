import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  fetchVoicemailGreeting,
  logout,
  uploadVoicemail,
  type Member,
} from "./lib/api";
import { usePresence, type PresenceSignalHandlers } from "./usePresence";
import { PresenceStrip } from "./PresenceStrip";
import { Handset, type HookState } from "./Handset";
import { Phonebook } from "./Phonebook";
import type { MechanicalBellHandle } from "./MechanicalBell";
import {
  browserSoundPlayer,
  createHeldTonePlayer,
  createRingbackPlayer,
  createTransitionSoundPlayer,
  DIAL_TONE_FREQS,
  type HandsetTransition,
  type SoundEvent,
  type SoundHandle,
  type SoundPlayer,
} from "./lib/transitionSounds";
import { warmUpMicrophone, type MicWarmup } from "./lib/micWarmup";
import { micAvailability, type MicAvailability } from "./lib/mediaSupport";
import type { AudioErrorKind } from "./lib/liveKitRoom";
import { browserClock, type VoicemailDeps } from "./lib/voicemailFlow";
import {
  createBrowserRecorder,
  playBrowserClip,
  speakBrowserPrompt,
} from "./lib/voicemailMedia";
import { useVoicemail } from "./useVoicemail";
import { VoicemailPanel } from "./VoicemailPanel";
import { AnsweringMachine } from "./AnsweringMachine";
import { HomeSettings } from "./HomeSettings";
import { DeviceTabs } from "./DeviceTabs";
import { useMediaQuery } from "./useMediaQuery";
import {
  devicePanelId,
  deviceTabId,
  recallDeviceTab,
  rememberDeviceTab,
  type SideDevice,
} from "./lib/deviceTab";

/** Wide screens keep the phone in a left column and tab the right column;
 * narrower ones get the bottom tab bar (PR-H5). */
const WIDE_QUERY = "(min-width: 48rem)";

/** The device shown on a narrow screen. */
type NarrowView = "phone" | SideDevice;

/** The short notice shown when call audio failed to come up (PR-E4). */
const AUDIO_ERROR_TEXT: Record<AudioErrorKind, string> = {
  connect:
    "Couldn\u2019t connect call audio. Try hanging up and calling again.",
  microphone:
    "Couldn\u2019t use your microphone, so the other side can\u2019t hear you. You can still hear them.",
};

/** The page origin named in the insecure-origin warning. */
function pageOrigin(): string {
  return typeof window !== "undefined" ? window.location.origin : "";
}

interface HomeScreenProps {
  /** The identified member whose live session this screen holds open. */
  member: Member;
  /** The home's display name for the header ("" or absent when unnamed,
   * PR-G7). */
  homeName?: string;
  /** Called after "Leave Home" has logged this browser out, so the app can
   * clear its local identity and return to the create/login screen (Req
   * 18.7). */
  onLeaveHome: () => void;
  /** Called with the new name when this home is renamed, from this browser's
   * settings or another browser's (HOME_UPDATED, PR-H4). */
  onHomeNameChange?: (homeName: string) => void;
  /** Called when the backend revokes this browser's session because the
   * house key was changed elsewhere (SESSION_REVOKED, PR-H4). The app drops
   * the local identity and shows the login screen with a notice. */
  onSessionRevoked?: () => void;
  /** Plays the synthesized handset-lift / receiver-down / busy cue for a
   * transition (Req 7.3, 7.4, 11.3). Injectable so tests assert the cue without
   * real audio; defaults to the browser player. */
  playTransition?: (transition: HandsetTransition) => void;
  /** Plays a broader synthesized cue (off-hook, connect, busy) and returns a
   * stoppable handle for the sustained ones (busy loops until the line leaves
   * Busy). Injectable so tests drive the sound design without real audio;
   * defaults to the Web Audio player. */
  playSound?: SoundPlayer;
  /** Starts the CONTINUOUS dial tone (PR-C5): a flat, gapless 350+440 Hz held
   * tone that sustains until the returned handle is stopped (number staged /
   * line leaves Idle / hangup / unmount). Injectable so tests drive it without
   * real audio; defaults to the Web Audio held-tone player. */
  playDialTone?: () => SoundHandle;
  /** Starts the ringback (PR-G4): 440+480 Hz, 2s on / 4s off, played while a
   * call this browser placed rings the other home, until the returned handle
   * is stopped (answer / busy / machine answered / hangup / unmount).
   * Injectable so tests drive it without real audio; defaults to the Web Audio
   * ringback player. */
  playRingback?: () => SoundHandle;
  /** Primes microphone permission once when this home screen mounts (PR-B3), so
   * the mic is granted and warm before any call connects. Injectable so a test
   * asserts it is invoked on mount and that a rejection doesn't break render;
   * defaults to the real getUserMedia-based warm-up (a no-op under jsdom). */
  warmUpMic?: MicWarmup;
  /** Whether this page can use the microphone (PR-E3). When not "ok" the
   * screen warns that the mic is unavailable and points to the workaround.
   * Injectable so tests drive each case; defaults to the browser check. */
  micStatus?: MicAvailability;
  /** Overrides for the leave-a-message flow's seams (PR-F6): greeting fetch,
   * upload, playback, speech, beep, recorder, and clock. Injectable so tests
   * run the flow without real media; anything not given uses the browser
   * default (the beep defaults to the MACHINE_BEEP cue via playSound, and the
   * mic check to this screen's mic status). Read once per mount. */
  voicemail?: Partial<VoicemailDeps>;
  /** Forces the device layout (PR-H5): "wide" (phone on the left, folder
   * tabs on the right) or "narrow" (bottom tab bar). Injectable for tests;
   * defaults to the (min-width: 48rem) media query, and to wide where media
   * queries are unavailable. */
  layout?: "wide" | "narrow";
}

/**
 * The home screen shown once a member has identified themselves. It opens the
 * presence/signaling WebSocket for the member's home (heartbeating to stay
 * present) and lays the screen out as a header (home, member, Leave Home), one
 * status area, the presence strip (Who's_Home and Who's_On_The_Line, PR-H2),
 * then the devices (PR-H5): on wide screens the wall phone in a fixed left
 * column and the answering machine or the Phonebook behind folder tabs on the
 * right; on narrow screens one device at a time, picked from a bottom tab bar.
 * Hidden devices stay mounted so playback, drafts, and live updates go on.
 * The handset's
 * lift/hang-up toggles the on/off-hook artwork; the dial pad and phonebook both
 * flow through the shared handleDial, which sends a DIAL intent to the backend
 * (Req 6.4). An inbound RING rings the mechanical bell (Req 8.2); STOP_RING
 * silences it.
 */
export function HomeScreen({
  member,
  homeName = "",
  onLeaveHome,
  onHomeNameChange,
  onSessionRevoked,
  playTransition,
  playSound,
  playDialTone,
  playRingback,
  warmUpMic = warmUpMicrophone,
  micStatus,
  voicemail,
  layout: layoutOverride,
}: HomeScreenProps) {
  // The browser's mic availability does not change while the page is open, so
  // check it once per mount unless a test injected it.
  const [detectedMicStatus] = useState<MicAvailability>(() =>
    micAvailability(),
  );
  const mic = micStatus ?? detectedMicStatus;
  const [hook, setHook] = useState<HookState>("on-hook");
  // Which view fills the area under the status messages: the phone (presence
  // strip, phone, machine, phone book) or the home settings (PR-H4). The
  // phone view stays mounted while settings show, so the socket, the bell,
  // and any call keep running.
  const [view, setView] = useState<"phone" | "settings">("phone");
  // The device layout and the tab state (PR-H5). The right-column device
  // starts from the member's remembered choice; the narrow view always starts
  // on the phone.
  const prefersWide = useMediaQuery(WIDE_QUERY, true);
  const layout = layoutOverride ?? (prefersWide ? "wide" : "narrow");
  const [sideDevice, setSideDevice] = useState<SideDevice>(
    () => recallDeviceTab() ?? "machine",
  );
  const [narrowView, setNarrowView] = useState<NarrowView>("phone");
  // The inbox's unplayed count for the machine tab's badge, null until the
  // inbox has loaded.
  const [unplayedCount, setUnplayedCount] = useState<number | null>(null);
  // Set once the member picks a tab, so the first-load override below never
  // undoes a choice made while the inbox was loading.
  const deviceChosenRef = useRef(false);
  const firstCountSeenRef = useRef(false);
  // Guards the "Leave Home" button against a double-click while the logout
  // request is in flight.
  const [leaving, setLeaving] = useState(false);
  // The number currently staged to dial — set by the dial pad or by tapping a
  // phonebook contact. No longer surfaced as a persistent "Dialing XXXXX"
  // indicator (PR-D2 / D-PR-D2): the "Line: {callState}" readout is the single
  // source of call progress. The target is still tracked so the Busy signal can
  // name which number is busy (`{dialing} is busy …`).
  const [dialing, setDialing] = useState<number | null>(null);
  // Caller ID for the inbound call ringing this home (PR-G7): set by RING,
  // cleared by STOP_RING, and shown only while the line is Ringing.
  const [incoming, setIncoming] = useState<{
    fromHome: number;
    fromName: string;
  } | null>(null);
  // Bumped on every live PHONEBOOK_CHANGED push so the Phonebook re-fetches this
  // home's contacts without a manual refresh (PR-D4). A plain counter is the
  // simplest testable signal; the Phonebook includes it in its refresh deps.
  const [phonebookReloadToken, setPhonebookReloadToken] = useState(0);
  // The answering machine's live message-waiting lamp (PR-G5): undefined until
  // the first MESSAGE_WAITING push (the machine then derives it from the
  // inbox), and a token bumped on every push so the inbox re-fetches.
  const [messageWaiting, setMessageWaiting] = useState<boolean | undefined>(
    undefined,
  );
  const [inboxReloadToken, setInboxReloadToken] = useState(0);
  // The mechanical bell, rung/stopped imperatively on inbound RING/STOP_RING.
  const bellRef = useRef<MechanicalBellHandle>(null);
  // Plays the handset-lift / receiver-down clips on pickup/hangup (Req 7.3,
  // 7.4). Memoized so a single player instance lives for the screen's lifetime.
  const playTransitionRef = useRef(
    playTransition ?? createTransitionSoundPlayer(),
  );
  // Plays the broader cues (off-hook, connect, busy). One instance for the
  // screen's lifetime so the AudioContext is reused.
  const playSoundRef = useRef(playSound ?? browserSoundPlayer());
  // Starts the CONTINUOUS dial tone (PR-C5). A single held-tone player for the
  // screen's lifetime; when injected we use the test double, otherwise a Web
  // Audio held-tone player bound to the classic 350+440 Hz dial-tone pair. The
  // returned SoundHandle is held in dialToneRef exactly like before, so the
  // start/stop lifecycle is unchanged — only the sound is now gapless.
  const heldToneRef = useRef(createHeldTonePlayer());
  const startDialToneRef = useRef<() => SoundHandle>(
    playDialTone ?? (() => heldToneRef.current.start(DIAL_TONE_FREQS)),
  );
  // The live dial-tone handle while the receiver is off-hook with nothing
  // dialed yet; stopped as soon as a number is staged or the line leaves Idle.
  const dialToneRef = useRef<SoundHandle | null>(null);
  // The live busy-tone handle while this caller's line sits Busy; the busy tone
  // is a looped cadence, so it's held and stopped on the Busy exit / hangup.
  const busyToneRef = useRef<SoundHandle | null>(null);
  // Starts the ringback cadence (PR-G4), sharing the held-tone player (and so
  // the AudioContext) with the dial tone unless a test injected a double.
  const startRingbackRef = useRef<() => SoundHandle>(
    playRingback ?? (() => createRingbackPlayer(heldToneRef.current).start()),
  );
  // The live ringback handle while a call this browser placed is ringing.
  const ringbackRef = useRef<SoundHandle | null>(null);
  // True once this browser has sent a DIAL, until hangup or the line returns
  // to Idle. Housemates share the line state, so only the browser that placed
  // the call hears the ringback.
  const placedCallRef = useRef(false);

  // Stop the ringback if one is playing. Safe to call repeatedly.
  const stopRingback = useCallback(() => {
    ringbackRef.current?.stop();
    ringbackRef.current = null;
  }, []);

  // Stop the dial tone if one is playing. Safe to call repeatedly.
  const stopDialTone = useCallback(() => {
    dialToneRef.current?.stop();
    dialToneRef.current = null;
  }, []);

  // Stop the busy tone if one is playing. Safe to call repeatedly.
  const stopBusyTone = useCallback(() => {
    busyToneRef.current?.stop();
    busyToneRef.current = null;
  }, []);

  // Play a sustained/one-shot cue, returning the stop handle so looped cues
  // (dial tone, busy) can still be held and stopped.
  const playCue = useCallback((event: SoundEvent): SoundHandle => {
    return playSoundRef.current(event);
  }, []);

  // Play a handset transition (PICKUP / HANGUP / BUSY).
  const playTransitionCue = useCallback((transition: HandsetTransition) => {
    playTransitionRef.current(transition);
  }, []);

  // The leave-a-message flow (PR-F6), started by MACHINE_ANSWERED and ended
  // by the handset hang-up or the max length. Its seams are fixed for the
  // screen's lifetime; the beep reuses this screen's sound player so the
  // MACHINE_BEEP cue goes through the same path as every other cue.
  const [voicemailDeps] = useState<VoicemailDeps>(() => ({
    fetchGreeting: fetchVoicemailGreeting,
    upload: uploadVoicemail,
    playClip: playBrowserClip,
    speak: speakBrowserPrompt,
    playBeep: () => playSoundRef.current("MACHINE_BEEP"),
    createRecorder: () => createBrowserRecorder(),
    micStatus: () => mic,
    clock: browserClock,
    ...voicemail,
  }));
  const {
    state: voicemailState,
    start: startVoicemail,
    hangUp: hangUpVoicemail,
  } = useVoicemail(voicemailDeps, `${member.homeNumber}:${member.id}`);

  // Ring the bell on an inbound RING and silence it on STOP_RING. Held in a
  // memoized object so usePresence doesn't reconnect on every render. The bell
  // is a visible, labeled animation that conveys the ringing on its own.
  // The latest app callbacks, read from the stable signal handlers below so
  // a new closure from the parent never reconnects the socket.
  const appCallbacksRef = useRef({ onHomeNameChange, onSessionRevoked });
  appCallbacksRef.current = { onHomeNameChange, onSessionRevoked };
  const signals = useMemo<PresenceSignalHandlers>(
    () => ({
      onRing: (fromHome, fromName) => {
        setIncoming({ fromHome, fromName });
        // An incoming call brings the phone back from the settings view, and
        // to the front on a narrow screen (PR-H5).
        setView("phone");
        setNarrowView("phone");
        bellRef.current?.ring();
      },
      // Someone renamed this home (PR-H4): update the header.
      onHomeUpdated: (name) => {
        appCallbacksRef.current.onHomeNameChange?.(name);
      },
      // The house key was changed from another browser (PR-H4): this
      // session is gone. Clear the now-useless cookie and hand back to the
      // app, which shows the login screen with a notice.
      onSessionRevoked: () => {
        void logout().catch(() => undefined);
        appCallbacksRef.current.onSessionRevoked?.();
      },
      onStopRing: () => {
        setIncoming(null);
        bellRef.current?.stop();
      },
      // A contact changed on this home (any member added/edited/deleted one):
      // bump the reload token so the Phonebook re-fetches this home's contacts
      // live (PR-D4). The functional update keeps this closure stable so
      // usePresence never reconnects the socket.
      onPhonebookChanged: () => {
        setPhonebookReloadToken((t) => t + 1);
      },
      // The callee's machine answered this member's call: leave a message
      // (PR-F6). startVoicemail is stable, so the socket never reconnects.
      onMachineAnswered: (msg) => {
        // The line stays Dialing while the message is left, so the ringback
        // must be silenced here or it would overlap the greeting and beep.
        stopRingback();
        startVoicemail(msg);
      },
      // A message was left, played, or deleted on this home: update the
      // machine's lamp and re-fetch its inbox (PR-G5).
      onMessageWaiting: (waiting) => {
        setMessageWaiting(waiting);
        setInboxReloadToken((t) => t + 1);
      },
    }),
    [startVoicemail, stopRingback],
  );

  const {
    whosHome,
    callState,
    onTheLine,
    dial,
    pickup,
    hangup,
    audioBlocked,
    enableAudio,
    audioError,
  } = usePresence(member.homeNumber, member.id, signals);

  // Play the busy tone exactly once on the edge INTO Busy (Req 11.3): when the
  // backend reports this caller's competing dial hit a line a different call
  // already owns, the caller hears the busy signal. Tracking the previous state
  // means the tone fires on the transition, not on every re-render while the
  // line stays Busy.
  const prevCallStateRef = useRef(callState);
  useEffect(() => {
    const prev = prevCallStateRef.current;
    if (callState === "Busy" && prev !== "Busy") {
      // A competing dial hit an owned line: the looped busy tone (Req 11.3),
      // held so it stops when the line leaves Busy / the caller hangs up.
      stopDialTone();
      busyToneRef.current = playCue("BUSY");
    } else if (callState === "Active" && prev !== "Active") {
      // The room connected (answered / joined): a short connect blip.
      stopDialTone();
      stopBusyTone();
      playCue("CONNECT");
    } else if (callState !== "Idle" && prev === "Idle") {
      // Leaving Idle (dialing out, or a ring came in): the dial tone has no more
      // business playing.
      stopDialTone();
    }
    // Any exit from Busy silences the busy tone.
    if (callState !== "Busy" && prev === "Busy") {
      stopBusyTone();
    }
    // Ringback (PR-G4): the caller's line is Dialing from DIAL until pickup,
    // busy, or abort. Start it on the edge into Dialing when this browser
    // placed the call; any exit from Dialing silences it.
    if (callState === "Dialing" && prev !== "Dialing") {
      if (placedCallRef.current) {
        stopRingback();
        ringbackRef.current = startRingbackRef.current();
      }
    } else if (callState !== "Dialing" && prev === "Dialing") {
      stopRingback();
    }
    // Back to Idle: whatever this browser dialed is over.
    if (callState === "Idle") {
      placedCallRef.current = false;
    }
    prevCallStateRef.current = callState;
  }, [callState, stopDialTone, stopBusyTone, stopRingback, playCue]);

  // Never leave the dial tone, busy tone, or ringback running past unmount.
  useEffect(() => {
    return () => {
      stopDialTone();
      stopBusyTone();
      stopRingback();
    };
  }, [stopDialTone, stopBusyTone, stopRingback]);

  // Prime microphone permission once on entering the home (PR-B3). Requesting
  // the mic here — a legitimate in-app context, after login + identify — means
  // permission is granted and the mic is warm BEFORE any call connects, so a
  // pickup publishes audio instantly rather than stalling on a permission
  // dialog. Kept in a ref so the warm-up fires exactly once per home-screen
  // mount and never re-prompts on a re-render (the injected helper closure
  // changes identity every render). A denial is swallowed inside the helper, so
  // this never throws and never breaks render or signaling.
  const warmUpMicRef = useRef(warmUpMic);
  warmUpMicRef.current = warmUpMic;
  useEffect(() => {
    void warmUpMicRef.current();
  }, []);

  // handleDial is the single dial entry point shared by the dial pad (via the
  // handset) and dial-from-phonebook (Req 6.4): both paths flow through here so
  // dialing a contact initiates a dial exactly like the dial pad does. With
  // lift-first dialing (PR-B4) the receiver is normally ALREADY off-hook when a
  // number is committed from the dial pad (handleLift lifted it and played the
  // dial tone). A phonebook tap can still fire while on-hook, so we lift the
  // receiver here if needed; either way we stop the dial tone, stage the
  // target, and send the DIAL intent to the backend, which rings the target's
  // present members. setHook("off-hook") is idempotent when already off-hook.
  const handleDial = useCallback(
    (homeNumber: number) => {
      // Committing a number ends the dial tone.
      stopDialTone();
      setDialing(homeNumber);
      // Dialing from the phone book shows the phone on a narrow screen
      // (PR-H5); on a wide screen the phone is always shown.
      setNarrowView("phone");
      // This browser placed the call, so it hears the ringback once the line
      // goes Dialing.
      placedCallRef.current = true;
      // Phonebook-from-cradle: a tap lifts the receiver before dialing. From
      // the dial pad the line is already off-hook, so this is a no-op there.
      setHook("off-hook");
      dial(homeNumber);
    },
    [dial, stopDialTone],
  );

  // Lifting the receiver while the line is ringing answers the call (Req 8.3 /
  // 8.4); lifting on an Active line joins the party line. Either way the
  // handset leaves the cradle, so play the prerecorded handset-lift sound
  // (Req 7.3) and animate the lift; otherwise it just goes off-hook to dial.
  const handleLift = useCallback(() => {
    setHook("off-hook");
    if (callState === "Ringing" || callState === "Active") {
      bellRef.current?.stop();
      playTransitionCue("PICKUP");
      pickup();
    } else {
      // Off-hook on an idle line with nothing dialed yet: the receiver-lift
      // clunk, then a sustained dial tone until a number is staged (Req 7.1
      // flow). The dial tone is stopped by handleDial / handleHangUp and by the
      // leaving-Idle effect above.
      playCue("OFF_HOOK");
      stopDialTone();
      dialToneRef.current = startDialToneRef.current();
    }
  }, [callState, pickup, stopDialTone, playCue, playTransitionCue]);

  // Hanging up returns the receiver to the cradle, clears the staged number,
  // silences any ring, plays the prerecorded receiver-down sound (Req 7.4),
  // animates the receiver dropping, and tells the backend to leave the call.
  const handleHangUp = useCallback(() => {
    setHook("on-hook");
    setDialing(null);
    bellRef.current?.stop();
    stopDialTone();
    stopBusyTone();
    stopRingback();
    placedCallRef.current = false;
    // Hanging up ends a voicemail too (PR-F6): before recording it cancels
    // the greeting/beep with nothing sent; while recording it stops the
    // recorder and uploads the message. HANGUP still goes to the backend,
    // which returns the line to Idle; the token outlives the hangup, so the
    // upload right after it is accepted.
    hangUpVoicemail();
    playTransitionCue("HANGUP");
    hangup();
  }, [
    hangup,
    stopDialTone,
    stopBusyTone,
    stopRingback,
    hangUpVoicemail,
    playTransitionCue,
  ]);

  // The member picked a right-column device: show it and remember it for the
  // next visit (PR-H5).
  const chooseSideDevice = useCallback((device: SideDevice) => {
    deviceChosenRef.current = true;
    setSideDevice(device);
    rememberDeviceTab(device);
  }, []);

  // The member picked a narrow-screen tab. Picking the machine or the phone
  // book also becomes the remembered right-column device.
  const chooseNarrowView = useCallback(
    (next: NarrowView) => {
      setNarrowView(next);
      if (next !== "phone") {
        chooseSideDevice(next);
      }
    },
    [chooseSideDevice],
  );

  // The inbox reported its unplayed count. On the first report, unplayed
  // messages put the machine in front of the remembered choice, unless the
  // member already picked a tab.
  const handleUnplayedCount = useCallback((count: number) => {
    setUnplayedCount(count);
    if (!firstCountSeenRef.current) {
      firstCountSeenRef.current = true;
      if (count > 0 && !deviceChosenRef.current) {
        setSideDevice("machine");
      }
    }
  }, []);

  // The machine tab's badge: the unplayed count once the inbox has loaded,
  // otherwise a plain badge while MESSAGE_WAITING says messages wait.
  const machineBadge: number | true | undefined =
    unplayedCount !== null
      ? unplayedCount > 0
        ? unplayedCount
        : undefined
      : messageWaiting === true
        ? true
        : undefined;
  const wide = layout === "wide";
  const phoneHidden = !wide && narrowView !== "phone";
  const machineHidden = wide
    ? sideDevice !== "machine"
    : narrowView !== "machine";
  const phonebookHidden = wide
    ? sideDevice !== "phonebook"
    : narrowView !== "phonebook";

  // Leave Home (Req 18.6, 18.7): revoke ONLY this browser's session server-side
  // and clear its cookie, then hand back to the app to drop the local identity
  // and return to the create/login screen. Logout is per-session by
  // construction, so another browser on the same home is untouched. Even if the
  // network call fails we still leave locally — the member asked to go, and the
  // cookie/session being stranded is far less bad than trapping them on the
  // home screen.
  const handleLeaveHome = useCallback(async () => {
    setLeaving(true);
    try {
      await logout();
    } catch {
      // Non-fatal: fall through to clearing local state regardless.
    } finally {
      onLeaveHome();
    }
  }, [onLeaveHome]);

  return (
    <div className="home-screen">
      {/* Header (PR-G6): which home this is, who is signed in, and the way
          out. A named home shows its name with the number underneath; an
          unnamed (older) home shows only its number. The house key is never
          shown here (PR-G7). */}
      <header className="home-header">
        <div className="home-header__identity">
          <h2 className="home-header__home">
            {homeName !== "" ? homeName : `Home ${member.homeNumber}`}
          </h2>
          {homeName !== "" && (
            <p className="home-header__number">Home {member.homeNumber}</p>
          )}
          <p className="home-header__member">Signed in as {member.name}</p>
        </div>
        <div className="home-header__actions">
          <button
            type="button"
            className="leave-home configure-home"
            onClick={() => setView("settings")}
            aria-pressed={view === "settings"}
          >
            Configure home
          </button>
          <button
            type="button"
            className="leave-home"
            onClick={() => void handleLeaveHome()}
            disabled={leaving}
          >
            {leaving ? "Leaving\u2026" : "Leave Home"}
          </button>
        </div>
      </header>
      {/* The single status area (PR-G6 / D-PR-G6). Every active message
          renders here, in priority order, so nothing stacks elsewhere on the
          page: mic warning, audio error, enable-audio button, busy, voicemail
          progress, caller ID, shared-line note, then the line state. All
          active items show (not just the top one) because each carries
          something the member may need at once, e.g. the enable-audio button
          while an audio warning is up. */}
      <div className="home-status" data-testid="home-status">
        {/* The browser hides the mic on insecure origins (PR-E3): say so up
            front instead of letting calls go silently one-way. */}
        {mic !== "ok" && (
          <p className="mic-warning" role="alert" data-testid="mic-warning">
            {mic === "insecure-origin"
              ? `Your microphone is unavailable on this address (${pageOrigin()}). Browsers only allow the mic on HTTPS or localhost. See \u201cCalling between two computers\u201d in docs/development.md for the Chrome flag workaround.`
              : "Your microphone is unavailable: this browser doesn\u2019t support microphone access. Try a current version of Chrome."}
          </p>
        )}
        {/* Call audio failed to come up (PR-E4): never leave a silent call a
            mystery. Signaling is unaffected; this is only a notice. */}
        {audioError !== null && (
          <p className="audio-error" role="alert" data-testid="audio-error">
            {AUDIO_ERROR_TEXT[audioError]}
          </p>
        )}
        {/* The browser's autoplay policy blocked call audio (PR-E2): playback
            only resumes from a user gesture, so offer a clearly labeled
            button. */}
        {audioBlocked && (
          <button
            type="button"
            className="enable-audio"
            data-testid="enable-audio"
            onClick={enableAudio}
          >
            Click to enable call audio
          </button>
        )}
        {callState === "Busy" && (
          <div className="busy-signal" role="alert" data-testid="busy-signal">
            <span className="busy-signal__tone" aria-hidden="true" />
            <span className="busy-signal__text">
              {dialing !== null
                ? `${dialing} is busy — the line is in use. Hang up and try again.`
                : "The line is busy — hang up and try again."}
            </span>
          </div>
        )}
        {/* The callee's answering machine picked up (PR-F6): say plainly that
            the caller is leaving a message, for whom, and how long is left. */}
        <VoicemailPanel state={voicemailState} />
        {/* Caller ID on an incoming ring (PR-G7): the caller home's name and
            number, or just the number for an unnamed home. */}
        {callState === "Ringing" && incoming !== null && (
          <p className="caller-id" role="status" data-testid="caller-id">
            {incoming.fromName !== ""
              ? `Call from ${incoming.fromName} (${incoming.fromHome})`
              : `Call from ${incoming.fromHome}`}
          </p>
        )}
        {/* Shared-line lockout note (PR-D1): the home line is driven by one
            member at a time, so while the line is non-Idle the dial controls
            are disabled for everyone (canDial is Idle-only). This tells a
            housemate WHY the pad is inert. Answering/joining a ringing or
            active call via the handset lift stays available. Hidden when Idle
            (the normal dialable state). */}
        {callState !== "Idle" && (
          <p
            className="shared-line-note"
            role="status"
            data-testid="shared-line-note"
          >
            Someone at home is on the line.
          </p>
        )}
        <p className="call-state" role="status" data-call-state={callState}>
          Line: {callState}
        </p>
      </div>
      {view === "settings" && (
        <HomeSettings
          homeNumber={member.homeNumber}
          homeName={homeName}
          onHomeNameChange={(name) => onHomeNameChange?.(name)}
          onBack={() => setView("phone")}
        />
      )}
      {/* The phone view. Hidden, not unmounted, while the settings show so
          the bell, the handset, and the phone book keep their state. */}
      <div className="home-phone-view" hidden={view !== "phone"}>
        {/* Presence strip (PR-H2): who's home and who's on the line, as chip
          rows directly above the devices and their tabs. */}
        <PresenceStrip
          whosHome={whosHome}
          onTheLine={onTheLine}
          callState={callState}
          currentMemberId={member.id}
        />
        {/* The devices (PR-H5). Every device is always mounted; the ones not
            shown get the hidden attribute, so playback, a half-typed contact,
            a greeting recording, and live updates go on behind the tabs. */}
        <div
          className={`home-devices home-devices--${layout}`}
          data-testid="home-devices"
          data-layout={layout}
        >
          {!wide && (
            <DeviceTabs
              variant="bottom"
              tabs={[
                { id: "phone", label: "Phone" },
                { id: "machine", label: "Messages", badge: machineBadge },
                { id: "phonebook", label: "Phone book" },
              ]}
              selected={narrowView}
              onSelect={chooseNarrowView}
            />
          )}
          {/* The wall phone: always shown on wide screens, one of the tabs
              on narrow ones. */}
          <div
            className="home-devices__phone"
            {...(wide
              ? {}
              : {
                  role: "tabpanel",
                  id: devicePanelId("phone"),
                  "aria-labelledby": deviceTabId("phone"),
                })}
            hidden={phoneHidden}
          >
            <Handset
              ref={bellRef}
              hook={hook}
              callState={callState}
              onLift={handleLift}
              onHangUp={handleHangUp}
              onDial={handleDial}
            />
          </div>
          {/* The right column on wide screens: the answering machine or the
              phone book, behind folder tabs. */}
          <div className="home-devices__side">
            {wide && (
              <DeviceTabs
                variant="folder"
                tabs={[
                  {
                    id: "machine",
                    label: "Answering machine",
                    badge: machineBadge,
                  },
                  { id: "phonebook", label: "Phone book" },
                ]}
                selected={sideDevice}
                onSelect={chooseSideDevice}
              />
            )}
            <div
              className="device-panel device-panel--machine"
              role="tabpanel"
              id={devicePanelId("machine")}
              aria-labelledby={deviceTabId("machine")}
              hidden={machineHidden}
            >
              <AnsweringMachine
                homeNumber={member.homeNumber}
                messageWaiting={messageWaiting}
                reloadToken={inboxReloadToken}
                playSound={playCue}
                onUnplayedCountChange={handleUnplayedCount}
              />
            </div>
            <div
              className="device-panel device-panel--phonebook"
              role="tabpanel"
              id={devicePanelId("phonebook")}
              aria-labelledby={deviceTabId("phonebook")}
              hidden={phonebookHidden}
            >
              <Phonebook
                homeNumber={member.homeNumber}
                onDial={handleDial}
                reloadToken={phonebookReloadToken}
              />
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}
