/**
 * Frontend-only display helpers. Per the design (PR-3 / D-PR-3), the house key
 * is an 8-character alphanumeric string stored and compared in its canonical
 * form on the backend; any grouping such as "13A4-B82F" is purely a
 * presentation concern and lives here.
 */

/** normalizeHouseKey canonicalizes a user-typed key the way the backend does:
 * it strips hyphens and whitespace and uppercases the remainder, so
 * "13a4-b82f", "13A4-B82F", and "13A4B82F" all canonicalize to "13A4B82F". */
export function normalizeHouseKey(key: string): string {
  return key.replace(/[\s-]/g, "").toUpperCase();
}

/** formatHouseKey groups an 8-character house key as XXXX-XXXX for display. The
 * key is normalized first so a value already grouped or in mixed case still
 * renders consistently. */
export function formatHouseKey(key: string): string {
  const chars = normalizeHouseKey(key);
  return `${chars.slice(0, 4)}-${chars.slice(4)}`;
}

/** isValidHouseKey reports whether a typed key canonicalizes to exactly 8
 * hexadecimal characters, the rule the backend enforces (PR-G7). */
export function isValidHouseKey(key: string): boolean {
  return /^[0-9A-F]{8}$/.test(normalizeHouseKey(key));
}

/** groupHouseKeyInput renders a partly typed key for its input field: the
 * canonical characters (at most 8) with a hyphen after the fourth once a fifth
 * is typed, so the field always reads as XXXX-XXXX. Backspacing past the hyphen
 * works naturally because a 4-character key shows no hyphen. */
export function groupHouseKeyInput(key: string): string {
  const chars = normalizeHouseKey(key).slice(0, 8);
  return chars.length > 4 ? `${chars.slice(0, 4)}-${chars.slice(4)}` : chars;
}

/** generateHouseKey returns a fresh canonical house key (8 uppercase hex
 * characters) from 4 cryptographically random bytes. `fill` is the random
 * source, injectable for tests; it defaults to crypto.getRandomValues. */
export function generateHouseKey(
  fill: (bytes: Uint8Array) => Uint8Array = (bytes) =>
    crypto.getRandomValues(bytes),
): string {
  const bytes = fill(new Uint8Array(4));
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0"))
    .join("")
    .toUpperCase();
}

/** formatShortDateTime renders an ISO timestamp as a short local date and
 * time ("Oct 31, 9:41 PM") for the answering machine's messages and greeting.
 * An unparseable timestamp renders as "" rather than "Invalid Date". */
export function formatShortDateTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return "";
  }
  return d.toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "numeric",
    minute: "2-digit",
  });
}

/** The longest home name accepted, in characters after trimming (PR-G7). It
 * mirrors the backend's models.MaxHomeNameLen. */
export const MAX_HOME_NAME_LEN = 50;

/** homeNameError checks a home name the way the backend does (1 to
 * MAX_HOME_NAME_LEN characters after trimming, counted as code points like
 * the backend's rune count). It returns the message to show, or null when the
 * name is fine. Shared by create-home and home settings (PR-G7, PR-H4). */
export function homeNameError(name: string): string | null {
  const length = [...name.trim()].length;
  return length < 1 || length > MAX_HOME_NAME_LEN
    ? `Home name must be 1\u2013${MAX_HOME_NAME_LEN} characters.`
    : null;
}

/** The message shown for a house key that is not 8 hex characters. */
export const HOUSE_KEY_FORMAT_ERROR =
  "House key must be 8 characters, 0\u20139 and A\u2013F.";
