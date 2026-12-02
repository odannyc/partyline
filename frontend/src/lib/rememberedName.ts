/**
 * Per-home remembered name. The "who are you?" identity step remembers the name
 * a member last used in a given home so returning to that home pre-fills it (the
 * backend keys identity on the (home, name) pair, so the same name resolves to
 * the same member). Storage is namespaced per home number; a missing or
 * unavailable store simply yields no remembered name.
 */

const KEY_PREFIX = "partyline.memberName.";

function storageKey(homeNumber: number): string {
  return `${KEY_PREFIX}${homeNumber}`;
}

/** rememberName stores name as the remembered identity for a home. A blank
 * name clears any stored value. Storage errors (e.g. disabled localStorage)
 * are swallowed so identity still works without persistence. */
export function rememberName(homeNumber: number, name: string): void {
  try {
    const trimmed = name.trim();
    if (trimmed === "") {
      window.localStorage.removeItem(storageKey(homeNumber));
      return;
    }
    window.localStorage.setItem(storageKey(homeNumber), trimmed);
  } catch {
    // Non-fatal: identity proceeds without a remembered name.
  }
}

/** recallName returns the remembered name for a home, or an empty string when
 * none is stored or storage is unavailable. */
export function recallName(homeNumber: number): string {
  try {
    return window.localStorage.getItem(storageKey(homeNumber)) ?? "";
  } catch {
    return "";
  }
}
