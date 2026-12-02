import { useState, type FormEvent } from "react";
import { ApiError, createHome } from "./lib/api";
import {
  formatHouseKey,
  HOUSE_KEY_FORMAT_ERROR,
  homeNameError,
  isValidHouseKey,
} from "./lib/format";
import { HouseKeyField, KeyCopyControls } from "./HouseKeyField";
import { useKeyCopy, type CopyText } from "./useKeyCopy";

export { MAX_HOME_NAME_LEN } from "./lib/format";
export type { CopyText } from "./useKeyCopy";

interface CreateHomeScreenProps {
  /** Called when the member picks "Continue" after the home was created. The
   * create response already logged this browser in (PR-1), so the app moves
   * straight to the "who are you?" step. */
  onCreated: (homeNumber: number, homeName: string) => void;
  /** Returns to the login screen without creating anything. */
  onBack: () => void;
  /** Random source for "Generate key"; defaults to crypto.getRandomValues. */
  randomFill?: (bytes: Uint8Array) => Uint8Array;
  /** Clipboard writer for the copy button; defaults to navigator.clipboard. */
  copyText?: CopyText;
}

/**
 * CreateHomeScreen is the separate create-home form (PR-G7). It explains what a
 * home is, asks for a home name and a house key (typed, or filled by "Generate
 * key"), and tells the member to write the key down because it will not be
 * shown again. On success it shows the new Home Number (assigned by the
 * backend) with a "Continue" button into the identity step. The key is shown
 * only on this screen; the home screen never shows it.
 */
export function CreateHomeScreen({
  onCreated,
  onBack,
  randomFill,
  copyText,
}: CreateHomeScreenProps) {
  const [name, setName] = useState("");
  // The key is held in its canonical form (uppercase, no hyphen, at most 8
  // characters) and displayed grouped as XXXX-XXXX.
  const [key, setKey] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const copy = useKeyCopy(copyText);
  const [created, setCreated] = useState<{
    homeNumber: number;
    homeName: string;
  } | null>(null);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmed = name.trim();
    const nameError = homeNameError(trimmed);
    if (nameError !== null) {
      setError(nameError);
      return;
    }
    if (!isValidHouseKey(key)) {
      setError(HOUSE_KEY_FORMAT_ERROR);
      return;
    }
    setError(null);
    setCreating(true);
    try {
      const home = await createHome(trimmed, key);
      setCreated({
        homeNumber: home.homeNumber,
        homeName: home.homeName ?? trimmed,
      });
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "could not create home");
    } finally {
      setCreating(false);
    }
  }

  if (created !== null) {
    return (
      <div className="auth">
        <section aria-labelledby="created-heading" className="auth-card">
          <h2 id="created-heading">Your home is ready</h2>
          <p>
            {created.homeName} has home number{" "}
            <strong data-testid="new-home-number">{created.homeNumber}</strong>.
          </p>
          <div className="key-reveal">
            <p>
              House key: <strong>{formatHouseKey(key)}</strong>
            </p>
            <p className="key-warning">
              Write this down. It will not be shown again.
            </p>
            <KeyCopyControls houseKey={key} copy={copy} />
          </div>
          <button
            type="button"
            onClick={() => onCreated(created.homeNumber, created.homeName)}
          >
            Continue
          </button>
        </section>
      </div>
    );
  }

  return (
    <div className="auth">
      <section aria-labelledby="create-home-heading" className="auth-card">
        <h2 id="create-home-heading">Create a home</h2>
        <p>
          A home is one shared phone number and one shared house key for
          everyone in your household. There are no personal accounts: anyone
          with the number and key can enter.
        </p>
        <form onSubmit={handleSubmit} noValidate>
          <label htmlFor="home-name">Home name</label>
          <input
            id="home-name"
            name="homeName"
            autoComplete="off"
            placeholder="The Addams"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <HouseKeyField
            id="new-house-key"
            label="House key"
            value={key}
            onChange={setKey}
            copy={copy}
            randomFill={randomFill}
          />
          {error && (
            <p className="auth-error" role="alert">
              {error}
            </p>
          )}
          <button type="submit" disabled={creating}>
            {creating ? "Creating\u2026" : "Create home"}
          </button>
        </form>
        <button type="button" className="link-button" onClick={onBack}>
          Back to login
        </button>
      </section>
    </div>
  );
}
