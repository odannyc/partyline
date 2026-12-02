/**
 * Alphabetical index for the address-book phonebook (PR-H3 / D-PR-H3): sort
 * contacts by name and group them under the A–Z thumb-tab letters, with
 * names that do not start with a letter under "#".
 */

/** The thumb-tab letters down the edge of the book, in display order. */
export const INDEX_LETTERS: readonly string[] = [
  ..."ABCDEFGHIJKLMNOPQRSTUVWXYZ",
  "#",
];

/** The bucket for names that do not start with a letter A–Z. */
export const OTHER_LETTER = "#";

/** A contact-like entry; only the name is needed to index it. */
interface Named {
  name: string;
}

/** One letter's section of the book. */
export interface ContactGroup<T extends Named> {
  letter: string;
  contacts: T[];
}

/**
 * The index letter a name files under: its first character, uppercased with
 * accents stripped (so "émile" files under E), or "#" when that is not A–Z.
 */
export function indexLetter(name: string): string {
  const first = name
    .trim()
    .charAt(0)
    .normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "")
    .toUpperCase();
  return /^[A-Z]$/.test(first) ? first : OTHER_LETTER;
}

/** Case-insensitive, locale-aware name order (ties keep the input order). */
export function compareNames(a: string, b: string): number {
  return a.localeCompare(b, undefined, { sensitivity: "base" });
}

/** A copy of the contacts sorted by name. */
export function sortContacts<T extends Named>(contacts: readonly T[]): T[] {
  return [...contacts].sort((a, b) => compareNames(a.name, b.name));
}

/**
 * The contacts sorted by name and grouped by index letter, in tab order
 * (A–Z, then "#"). Letters with no contacts are left out.
 */
export function groupContacts<T extends Named>(
  contacts: readonly T[],
): ContactGroup<T>[] {
  const byLetter = new Map<string, T[]>();
  for (const c of sortContacts(contacts)) {
    const letter = indexLetter(c.name);
    const bucket = byLetter.get(letter);
    if (bucket) {
      bucket.push(c);
    } else {
      byLetter.set(letter, [c]);
    }
  }
  return INDEX_LETTERS.filter((l) => byLetter.has(l)).map((letter) => ({
    letter,
    contacts: byLetter.get(letter) ?? [],
  }));
}
