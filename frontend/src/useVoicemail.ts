import { useCallback, useEffect, useRef, useState } from "react";
import {
  createVoicemailFlow,
  VOICEMAIL_IDLE,
  type VoicemailDeps,
  type VoicemailFlow,
  type VoicemailState,
} from "./lib/voicemailFlow";
import type { MachineAnsweredMsg } from "./lib/wsMessages";

/** What useVoicemail returns: the flow's current state for the panel, plus
 * the two inputs that drive it. */
export interface VoicemailControls {
  state: VoicemailState;
  /** Start (or replace) the leave-a-message flow for a MACHINE_ANSWERED. */
  start: (offer: MachineAnsweredMsg) => void;
  /** The caller hung up: cancel before recording, or stop and upload. */
  hangUp: () => void;
}

/**
 * useVoicemail runs the caller-side voicemail flow (PR-F6) for one identity.
 * The flow is created per identityKey and disposed on unmount or when the key
 * changes, which stops all audio and releases the mic without uploading. The
 * deps are read when the flow is created, so callers should pass a stable
 * object.
 */
export function useVoicemail(
  deps: VoicemailDeps,
  identityKey: string,
): VoicemailControls {
  const [state, setState] = useState<VoicemailState>(VOICEMAIL_IDLE);
  const flowRef = useRef<VoicemailFlow | null>(null);
  const depsRef = useRef(deps);
  depsRef.current = deps;

  useEffect(() => {
    setState(VOICEMAIL_IDLE);
    const flow = createVoicemailFlow(depsRef.current, setState);
    flowRef.current = flow;
    return () => {
      flow.dispose();
      if (flowRef.current === flow) {
        flowRef.current = null;
      }
    };
  }, [identityKey]);

  const start = useCallback((offer: MachineAnsweredMsg) => {
    flowRef.current?.start(offer);
  }, []);
  const hangUp = useCallback(() => {
    flowRef.current?.hangUp();
  }, []);

  return { state, start, hangUp };
}
