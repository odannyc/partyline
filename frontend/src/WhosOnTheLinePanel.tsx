import type { MemberView } from "./lib/wsMessages";

interface WhosOnTheLinePanelProps {
  /** The members currently participating in the Active call (the party line),
   * populated live from ON_THE_LINE. Empty whenever no call is up. */
  members?: MemberView[];
  /** True while the home's line is Active, so the "on air" lamps glow
   * (PR-H2). */
  active?: boolean;
}

/**
 * Who's_On_The_Line group of the presence strip (PR-H2): the members sharing
 * the Active call, as compact chips with an amber "on air" lamp that glows
 * while the line is Active. Reads "Line's quiet." when nobody is on a call.
 *
 * Validates: Requirement 7.5 (Who's_Home and Who's_On_The_Line shown as
 * distinct groups) and Requirement 10.6 (distinct from Who's_Home).
 */
export function WhosOnTheLinePanel({
  members = [],
  active = false,
}: WhosOnTheLinePanelProps) {
  return (
    <section
      aria-labelledby="on-the-line-heading"
      className="on-the-line-panel presence-group"
      data-line-active={active ? "true" : "false"}
    >
      <h2 id="on-the-line-heading" className="presence-group__heading">
        Who&rsquo;s On The Line
      </h2>
      {members.length === 0 ? (
        <p className="on-the-line-empty presence-group__empty" role="status">
          Line&rsquo;s quiet.
        </p>
      ) : (
        <ul className="on-the-line-list presence-chips">
          {members.map((m) => (
            <li key={m.id} className="on-the-line-member presence-chip">
              <span
                className={
                  active
                    ? "presence-chip__lamp presence-chip__lamp--lit"
                    : "presence-chip__lamp"
                }
                aria-hidden="true"
              />
              {m.name}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
