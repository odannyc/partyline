import { useState, type FormEvent } from "react";
import {
  ApiError,
  identifyMember,
  updateSessionName,
  type Member,
} from "./lib/api";
import { recallName, rememberName } from "./lib/rememberedName";

/** Upper bound on a member name, mirroring models.MaxMemberNameLen on the
 * backend (PR-7). Counted in code points, not bytes. */
const MAX_MEMBER_NAME_LEN = 100;

interface IdentityScreenProps {
  /** The home the member just logged in to. */
  homeNumber: number;
  /** Called once a member identity is established. */
  onIdentified: (member: Member) => void;
}

/**
 * "Who are you?" step shown after login. A member enters a freeform name — no
 * per-person password — to establish an identity scoped to the home. The name
 * last used in this home is remembered and pre-filled, so returning members map
 * straight back to their identity (the backend keys identity on the home+name
 * pair). An empty name is rejected and the field is re-prompted.
 */
export function IdentityScreen({
  homeNumber,
  onIdentified,
}: IdentityScreenProps) {
  const [name, setName] = useState(() => recallName(homeNumber));
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmed = name.trim();
    if (trimmed === "") {
      setError("Please enter a name.");
      return;
    }
    // Belt-and-suspenders bound that mirrors the backend (1..100 chars after
    // trimming, PR-7). The server stays authoritative; this just gives instant
    // feedback. Length is counted in code points via the spread so a multi-byte
    // name is bounded by its visible length, matching the server's rune count.
    if ([...trimmed].length > MAX_MEMBER_NAME_LEN) {
      setError(`Name must be ${MAX_MEMBER_NAME_LEN} characters or fewer.`);
      return;
    }
    setSubmitting(true);
    setError(null);
    try {
      const member = await identifyMember(homeNumber, trimmed);
      // Remember the normalized name the backend accepted so a return visit to
      // this home pre-fills the same identity. The localStorage copy is a fast
      // client cache.
      rememberName(homeNumber, member.name);
      // Also persist the name onto this browser's session so a later reload
      // restores it server-side via whoami (Req 18.10). Best-effort: a failure
      // here must never block entering the home — the name is non-authenticating
      // convenience data and the local cache already holds it.
      void updateSessionName(member.name).catch(() => {
        // Non-fatal: the session name stays whatever it was; the local cache and
        // in-memory identity still land the member on the home screen.
      });
      onIdentified(member);
    } catch (err) {
      if (err instanceof ApiError) {
        setError(err.message);
      } else {
        setError("could not identify you");
      }
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <section aria-labelledby="identity-heading" className="auth-card">
      <h2 id="identity-heading">Who are you?</h2>
      <p>
        You&rsquo;re in home <strong>{homeNumber}</strong>. Tell your housemates
        who&rsquo;s home &mdash; enter the name they&rsquo;ll see.
      </p>
      <form onSubmit={handleSubmit}>
        <label htmlFor="member-name">Your name</label>
        <input
          id="member-name"
          name="name"
          autoComplete="off"
          value={name}
          onChange={(e) => setName(e.target.value)}
          maxLength={MAX_MEMBER_NAME_LEN}
          required
        />
        <button type="submit" disabled={submitting}>
          {submitting ? "Entering\u2026" : "Enter home"}
        </button>
      </form>
      {error && (
        <p className="auth-error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
