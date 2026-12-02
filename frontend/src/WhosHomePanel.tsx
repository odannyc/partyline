import type { MemberView } from "./lib/wsMessages";

interface WhosHomePanelProps {
  /** The current present roster for the member's home, as pushed over the
   * presence WebSocket. */
  members: MemberView[];
  /** The signed-in member's id, so their own chip reads "(you)" (PR-H2). */
  currentMemberId?: string;
}

/**
 * Who's_Home group of the presence strip (PR-H2). It lists the members
 * currently present in the home (a live connection and a recent heartbeat) as
 * compact chips with a green dot, and updates live as the backend pushes
 * WHOS_HOME. The signed-in member's chip is marked "(you)". When nobody is
 * present it shows a short empty state. Kept distinct from Who's_On_The_Line
 * (Req 7.5, 10.6).
 */
export function WhosHomePanel({
  members,
  currentMemberId,
}: WhosHomePanelProps) {
  return (
    <section
      aria-labelledby="whos-home-heading"
      className="whos-home-panel presence-group"
    >
      <h2 id="whos-home-heading" className="presence-group__heading">
        Who&rsquo;s Home
      </h2>
      {members.length === 0 ? (
        <p className="whos-home-empty presence-group__empty" role="status">
          Nobody&rsquo;s home right now.
        </p>
      ) : (
        <ul className="whos-home-list presence-chips">
          {members.map((m) => (
            <li key={m.id} className="whos-home-member presence-chip">
              <span
                className="presence-chip__dot presence-chip__dot--home"
                aria-hidden="true"
              />
              {m.name}
              {m.id === currentMemberId && (
                <span className="presence-chip__you"> (you)</span>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
