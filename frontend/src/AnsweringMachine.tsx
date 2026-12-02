import { useState } from "react";
import { AnsweringMachinePanel } from "./AnsweringMachinePanel";
import { GreetingRecorder } from "./GreetingRecorder";
import type { SoundEvent } from "./lib/transitionSounds";

interface AnsweringMachineProps {
  /** The home whose inbox and greeting this machine manages. */
  homeNumber: number;
  /** The live message-waiting indicator from the MESSAGE_WAITING push, or
   * undefined until the first push arrives (the lamp then derives from the
   * loaded inbox). */
  messageWaiting?: boolean;
  /** Bumped on each MESSAGE_WAITING push so the inbox re-fetches in place. */
  reloadToken?: number;
  /** Plays the machine's tape-click and beep cues. Injectable for tests. */
  playSound?: (event: SoundEvent) => void;
  /** Called with the inbox's unplayed count once loaded and on each change,
   * for the badge on the machine's tab (PR-H5). */
  onUnplayedCountChange?: (count: number) => void;
}

/**
 * AnsweringMachine is the household's tabletop answering machine on the home
 * screen (PR-G5): a 1960s-70s cabinet holding the tape deck (cassette window,
 * message lamp, two-digit counter), the message list with its Play and Delete
 * keys, and the outgoing-greeting controls. It composes the existing inbox
 * (AnsweringMachinePanel) and greeting recorder (GreetingRecorder) without
 * changing their API calls; it only joins them so the reels also turn while a
 * greeting records or plays back (PR-H1).
 */
export function AnsweringMachine({
  homeNumber,
  messageWaiting,
  reloadToken,
  playSound,
  onUnplayedCountChange,
}: AnsweringMachineProps) {
  const [recording, setRecording] = useState(false);
  const [greetingPlaying, setGreetingPlaying] = useState(false);

  return (
    <section
      aria-labelledby="answering-machine-heading"
      className="answering-machine"
    >
      <div className="answering-machine__plate">
        <h2 id="answering-machine-heading">Answering machine</h2>
        <span className="answering-machine__model" aria-hidden="true">
          Party Line Answer-Phone · Model 1966
        </span>
      </div>
      <AnsweringMachinePanel
        homeNumber={homeNumber}
        messageWaiting={messageWaiting}
        reloadToken={reloadToken}
        playSound={playSound}
        recording={recording}
        greetingPlaying={greetingPlaying}
        onUnplayedCountChange={onUnplayedCountChange}
      />
      <GreetingRecorder
        homeNumber={homeNumber}
        onRecordingChange={setRecording}
        onPlayingChange={setGreetingPlaying}
      />
    </section>
  );
}
