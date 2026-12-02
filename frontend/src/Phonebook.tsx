import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type FormEvent,
} from "react";
import {
  addContact,
  ApiError,
  deleteContact,
  listContacts,
  updateContact,
  type Contact,
} from "./lib/api";
import { groupContacts, INDEX_LETTERS } from "./lib/phonebookIndex";

/** The DOM id of a letter's section heading ("#" becomes "num"). */
function letterId(letter: string): string {
  return `phonebook-letter-${letter === "#" ? "num" : letter}`;
}

/** A small cobweb in the corner of the cover: the spooky theme as an accent,
 * matching the one on the 2554 phone (Req 11.1, PR-H3). */
const COBWEB = (
  <svg
    className="phonebook__web"
    viewBox="0 0 40 40"
    aria-hidden="true"
    focusable="false"
  >
    <path d="M40 0L0 0M40 0L6 18M40 0L16 32M40 0L28 38M40 0L40 40" />
    <path d="M30 0Q32 5 34 7Q35 11 36 15Q37 18 40 21" />
    <path d="M18 0Q22 8 25 13Q28 21 30 26Q34 31 40 32" />
    <path d="M7 0Q12 10 13 15Q17 25 20 28Q25 35 32 39" />
  </svg>
);

/** Smooth scrolling, unless the member asked for reduced motion. */
function scrollBehavior(): "auto" | "smooth" {
  const reduce =
    typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  return reduce ? "auto" : "smooth";
}

/** The shortest valid Home Number; a target below this is not dialable and the
 * backend rejects it (mirrored here only to spare an obvious round-trip). */
const MIN_HOME_NUMBER = 10000;

interface PhonebookProps {
  /** The owning home whose phonebook this edits. Every read/write is scoped to
   * this home by the backend, so the editor can never touch another home's
   * contacts. */
  homeNumber: number;
  /**
   * Dial-from-phonebook: called with a contact's target Home Number when the
   * member taps "Dial" on a saved contact. This triggers the same frontend dial
   * flow the dial pad uses (the real call signaling is wired in task 4.3); the
   * phonebook only supplies the number.
   */
  onDial?: (homeNumber: number) => void;
  /**
   * A monotonically changing token that forces a re-fetch of the current home's
   * contacts whenever it changes. HomeScreen bumps it on a live
   * PHONEBOOK_CHANGED push (PR-D4) so a contact another member adds/edits/
   * deletes shows up here without a manual refresh. It only re-fetches THIS
   * home's contacts (the REST read is already home-scoped); the fetch itself is
   * unchanged.
   */
  reloadToken?: number;
}

/** Draft is the working state of the add/edit form. The number is kept as a
 * string while typing so a partially entered value does not coerce to NaN. */
interface Draft {
  id: string | null; // null while adding, set while editing an existing contact
  name: string;
  number: string;
}

const emptyDraft: Draft = { id: null, name: "", number: "" };

/**
 * Phonebook editor: the per-home list of saved contacts with add, edit, delete,
 * and dial-from-phonebook. It loads the owning home's contacts on mount (and
 * whenever the home changes), and keeps the list in sync after each mutation.
 * The form doubles as add (no id) and edit (existing id). Validation failures
 * from the backend (empty name, invalid 5-digit number) surface as an inline
 * error.
 *
 * It is drawn as a 1960s-70s spiral-bound telephone address book (PR-H3):
 * contacts sorted by name and grouped under letter headings on a lined page,
 * with A–Z thumb tabs down the right edge that jump to a letter. Tabs for
 * letters with no contacts are disabled.
 *
 * Validates: Requirements 6.1 (save a contact), 6.2 (view), 6.3 (edit),
 * 6.4 (dial a contact), 6.5 (per-home), 6.6 (reject an invalid number),
 * PR-H3 (old-school phone book).
 */
export function Phonebook({
  homeNumber,
  onDial,
  reloadToken = 0,
}: PhonebookProps) {
  const [contacts, setContacts] = useState<Contact[]>([]);
  const [draft, setDraft] = useState<Draft>(emptyDraft);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);

  const refresh = useCallback(async () => {
    try {
      setContacts(await listContacts(homeNumber));
    } catch (err) {
      setError(
        err instanceof ApiError ? err.message : "could not load contacts",
      );
    } finally {
      setLoading(false);
    }
  }, [homeNumber]);

  useEffect(() => {
    setLoading(true);
    setDraft(emptyDraft);
    setError(null);
    void refresh();
  }, [refresh]);

  // Live re-fetch on a PHONEBOOK_CHANGED push (PR-D4): when HomeScreen bumps the
  // reload token, pull the home's contacts again so a change another member
  // made appears without a manual refresh. This is a background sync — it does
  // NOT reset the spinner or the in-progress add/edit draft. The initial mount
  // is already covered by the effect above (which runs for the starting token),
  // so this skips the first render to avoid a duplicate fetch.
  const didMountRef = useRef(false);
  useEffect(() => {
    if (!didMountRef.current) {
      didMountRef.current = true;
      return;
    }
    void refresh();
  }, [reloadToken, refresh]);

  const resetDraft = () => setDraft(emptyDraft);

  const submit = useCallback(
    async (e: FormEvent) => {
      e.preventDefault();
      setError(null);

      const trimmed = draft.name.trim();
      if (trimmed === "") {
        setError("please enter a name");
        return;
      }
      const num = Number(draft.number);
      if (!Number.isInteger(num) || num < MIN_HOME_NUMBER) {
        setError("contact number must be a valid 5-digit home number");
        return;
      }

      try {
        if (draft.id === null) {
          await addContact(homeNumber, { name: trimmed, number: num });
        } else {
          await updateContact(homeNumber, draft.id, {
            name: trimmed,
            number: num,
          });
        }
        resetDraft();
        await refresh();
      } catch (err) {
        setError(
          err instanceof ApiError ? err.message : "could not save contact",
        );
      }
    },
    [draft, homeNumber, refresh],
  );

  const edit = (c: Contact) =>
    setDraft({ id: c.id, name: c.name, number: String(c.number) });

  const remove = useCallback(
    async (c: Contact) => {
      setError(null);
      try {
        await deleteContact(homeNumber, c.id);
        // If we were editing the contact we just removed, drop back to add mode.
        setDraft((d) => (d.id === c.id ? emptyDraft : d));
        await refresh();
      } catch (err) {
        setError(
          err instanceof ApiError ? err.message : "could not delete contact",
        );
      }
    },
    [homeNumber, refresh],
  );

  const groups = useMemo(() => groupContacts(contacts), [contacts]);
  const filledLetters = useMemo(
    () => new Set(groups.map((g) => g.letter)),
    [groups],
  );

  // A thumb tab jumps to its letter: scroll the page of entries so the
  // letter's heading sits at the top, and move focus there so keyboard and
  // screen-reader users land on the same spot. Scrolling only the entries
  // container keeps the rest of the screen still. jsdom has no layout or
  // scrolling, so the scroll call is guarded.
  const entriesRef = useRef<HTMLDivElement>(null);
  const jumpTo = (letter: string) => {
    const heading = document.getElementById(letterId(letter));
    if (!heading) return;
    heading.focus({ preventScroll: true });
    const entries = entriesRef.current;
    if (entries && typeof entries.scrollTo === "function") {
      entries.scrollTo({ top: heading.offsetTop, behavior: scrollBehavior() });
    }
  };

  return (
    <section aria-labelledby="phonebook-heading" className="phonebook-panel">
      {COBWEB}
      <h2 id="phonebook-heading" className="phonebook__title">
        Phonebook
      </h2>

      <div className="phonebook__book">
        <div className="phonebook__spiral" aria-hidden="true" />

        <div className="phonebook__page">
          <form className="phonebook-form" onSubmit={submit}>
            <label className="phonebook-field">
              <span>Name</span>
              <input
                type="text"
                value={draft.name}
                onChange={(e) =>
                  setDraft((d) => ({ ...d, name: e.target.value }))
                }
                placeholder="e.g. Grandma"
              />
            </label>
            <label className="phonebook-field phonebook-field--number">
              <span>Number</span>
              <input
                type="text"
                inputMode="numeric"
                value={draft.number}
                onChange={(e) =>
                  setDraft((d) => ({
                    ...d,
                    // Keep only digits so the field never holds a non-number.
                    number: e.target.value.replace(/\D/g, "").slice(0, 5),
                  }))
                }
                placeholder="10002"
              />
            </label>
            <div className="phonebook-form__actions">
              <button type="submit" className="phonebook-save">
                {draft.id === null ? "Add contact" : "Save changes"}
              </button>
              {draft.id !== null && (
                <button
                  type="button"
                  className="phonebook-cancel"
                  onClick={resetDraft}
                >
                  Cancel
                </button>
              )}
            </div>
          </form>

          {error && (
            <p className="phonebook-error" role="alert">
              {error}
            </p>
          )}

          <div className="phonebook-entries" ref={entriesRef}>
            {loading ? (
              <p className="phonebook-empty" role="status">
                Loading contacts&hellip;
              </p>
            ) : contacts.length === 0 ? (
              <p className="phonebook-empty" role="status">
                No saved contacts yet.
              </p>
            ) : (
              groups.map((g) => (
                <div key={g.letter} className="phonebook-group">
                  <h3
                    id={letterId(g.letter)}
                    className="phonebook-group__letter"
                    tabIndex={-1}
                  >
                    {g.letter}
                  </h3>
                  <ul className="phonebook-list">
                    {g.contacts.map((c) => (
                      <li key={c.id} className="phonebook-contact">
                        <span className="phonebook-contact__line">
                          <span className="phonebook-contact__name">
                            {c.name}
                          </span>
                          <span
                            className="phonebook-contact__leader"
                            aria-hidden="true"
                          />
                          <span className="phonebook-contact__number">
                            {c.number}
                          </span>
                        </span>
                        <span className="phonebook-contact__actions">
                          <button
                            type="button"
                            className="phonebook-dial"
                            onClick={() => onDial?.(c.number)}
                            aria-label={`Dial ${c.name}`}
                          >
                            Dial
                          </button>
                          <button
                            type="button"
                            className="phonebook-edit"
                            onClick={() => edit(c)}
                            aria-label={`Edit ${c.name}`}
                          >
                            Edit
                          </button>
                          <button
                            type="button"
                            className="phonebook-delete"
                            onClick={() => void remove(c)}
                            aria-label={`Delete ${c.name}`}
                          >
                            Delete
                          </button>
                        </span>
                      </li>
                    ))}
                  </ul>
                </div>
              ))
            )}
          </div>
        </div>

        <nav className="phonebook__tabs" aria-label="Phonebook index">
          {INDEX_LETTERS.map((letter) => (
            <button
              key={letter}
              type="button"
              className="phonebook__tab"
              onClick={() => jumpTo(letter)}
              disabled={!filledLetters.has(letter)}
              aria-label={`Jump to ${letter}`}
            >
              {letter}
            </button>
          ))}
        </nav>
      </div>
    </section>
  );
}
