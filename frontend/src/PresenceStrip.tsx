import type { CallStateValue, MemberView } from "./lib/wsMessages";
import { WhosHomePanel } from "./WhosHomePanel";
import { WhosOnTheLinePanel } from "./WhosOnTheLinePanel";

interface PresenceStripProps {
  /** The live Who's_Home roster (WHOS_HOME). */
  whosHome: MemberView[];
  /** The live Who's_On_The_Line roster (ON_THE_LINE). */
  onTheLine: MemberView[];
  /** The home's call state; the on-the-line lamps glow while it is Active. */
  callState: CallStateValue;
  /** The signed-in member's id, marked "(you)" in Who's_Home. */
  currentMemberId: string;
}

/**
 * The compact presence strip directly above the phone and answering machine
 * (PR-H2 / D-PR-H2). It holds the Who's_Home and Who's_On_The_Line groups side
 * by side as chip rows; they stay separate sections with their own headings
 * (Req 7.5, 10.6) and stack on narrow screens.
 */
export function PresenceStrip({
  whosHome,
  onTheLine,
  callState,
  currentMemberId,
}: PresenceStripProps) {
  return (
    <div className="presence-strip" data-testid="presence-strip">
      <WhosHomePanel members={whosHome} currentMemberId={currentMemberId} />
      <WhosOnTheLinePanel members={onTheLine} active={callState === "Active"} />
    </div>
  );
}
