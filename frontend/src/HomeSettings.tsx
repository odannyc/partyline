import { useState, type FormEvent } from "react";
import { ApiError, rekeyHome, renameHome } from "./lib/api";
import {
  formatHouseKey,
  HOUSE_KEY_FORMAT_ERROR,
  homeNameError,
  isValidHouseKey,
  normalizeHouseKey,
} from "./lib/format";
import { HouseKeyField } from "./HouseKeyField";
import { useKeyCopy, type CopyText } from "./useKeyCopy";

interface HomeSettingsProps {
  homeNumber: number;
  /** The current display name ("" for an unnamed home); prefills the form. */
  homeName: string;
  /** Called with the stored name after a successful rename so the header
   * updates in this browser (other browsers get HOME_UPDATED). */
  onHomeNameChange: (homeName: string) => void;
  /** Returns to the phone. */
  onBack: () => void;
  /** Random source for "Generate key"; defaults to crypto.getRandomValues. */
  randomFill?: (bytes: Uint8Array) => Uint8Array;
  /** Clipboard writer for "Copy key"; defaults to navigator.clipboard. */
  copyText?: CopyText;
}

/** The confirm-step question before a rekey (PR-H4). */
const REKEY_CONFIRM_TEXT =
  "Change the key? Everyone else in this home will be logged out.";

/** rekeyErrorText turns a failed rekey into a message for the member. */
function rekeyErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 401) {
      return "The current house key is wrong.";
    }
    if (err.status === 429) {
      return "Too many attempts. Wait a minute and try again.";
    }
    return err.message;
  }
  return "Could not change the house key.";
}

/**
 * HomeSettings is the "Configure home" view (PR-H4). It replaces the phone
 * area of the home screen and has two sections: the home name (prefilled,
 * validated like create home) and the house key (current key, new key typed
 * or generated with the shared key field, then an explicit confirm step).
 * The home number is shown but never changes.
 */
export function HomeSettings({
  homeNumber,
  homeName,
  onHomeNameChange,
  onBack,
  randomFill,
  copyText,
}: HomeSettingsProps) {
  const [name, setName] = useState(homeName);
  const [nameError, setNameError] = useState<string | null>(null);
  const [nameSaved, setNameSaved] = useState(false);
  const [savingName, setSavingName] = useState(false);

  const [currentKey, setCurrentKey] = useState("");
  const [newKey, setNewKey] = useState("");
  const [keyError, setKeyError] = useState<string | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [rekeying, setRekeying] = useState(false);
  // The new key (canonical) after a successful change, shown once more so the
  // member can check what they wrote down.
  const [changedKey, setChangedKey] = useState<string | null>(null);
  const copy = useKeyCopy(copyText);

  async function handleRename(e: FormEvent) {
    e.preventDefault();
    setNameSaved(false);
    const trimmed = name.trim();
    const error = homeNameError(trimmed);
    if (error !== null) {
      setNameError(error);
      return;
    }
    setNameError(null);
    setSavingName(true);
    try {
      const renamed = await renameHome(homeNumber, trimmed);
      setName(renamed.homeName);
      setNameSaved(true);
      onHomeNameChange(renamed.homeName);
    } catch (err) {
      setNameError(
        err instanceof ApiError ? err.message : "Could not save the name.",
      );
    } finally {
      setSavingName(false);
    }
  }

  // First press of "Change key": check both fields, then ask to confirm.
  function handleRekeySubmit(e: FormEvent) {
    e.preventDefault();
    setChangedKey(null);
    if (!isValidHouseKey(currentKey)) {
      setKeyError("Enter the current house key (8 characters).");
      return;
    }
    if (!isValidHouseKey(newKey)) {
      setKeyError(HOUSE_KEY_FORMAT_ERROR);
      return;
    }
    setKeyError(null);
    setConfirming(true);
  }

  async function confirmRekey() {
    setRekeying(true);
    try {
      await rekeyHome(homeNumber, normalizeHouseKey(currentKey), newKey);
      setChangedKey(newKey);
      setCurrentKey("");
      setNewKey("");
      setConfirming(false);
    } catch (err) {
      setKeyError(rekeyErrorText(err));
      setConfirming(false);
    } finally {
      setRekeying(false);
    }
  }

  return (
    <section className="home-settings" aria-labelledby="home-settings-heading">
      <div className="home-settings__top">
        <h2 id="home-settings-heading">Configure home</h2>
        <button type="button" className="leave-home" onClick={onBack}>
          Back to the phone
        </button>
      </div>
      <p className="home-settings__number">
        Home number {homeNumber} (this never changes)
      </p>

      <div className="home-settings__sections">
        <section className="auth-card" aria-labelledby="settings-name-heading">
          <h3 id="settings-name-heading">Home name</h3>
          <form onSubmit={handleRename} noValidate>
            <label htmlFor="settings-home-name">Home name</label>
            <input
              id="settings-home-name"
              name="homeName"
              autoComplete="off"
              value={name}
              onChange={(e) => {
                setName(e.target.value);
                setNameSaved(false);
              }}
            />
            {nameError && (
              <p className="auth-error" role="alert">
                {nameError}
              </p>
            )}
            {nameSaved && (
              <p className="auth-success" role="status">
                Home name saved.
              </p>
            )}
            <button type="submit" disabled={savingName}>
              {savingName ? "Saving\u2026" : "Save name"}
            </button>
          </form>
        </section>

        <section className="auth-card" aria-labelledby="settings-key-heading">
          <h3 id="settings-key-heading">House key</h3>
          <p>
            Changing the key logs out every other browser in this home. They
            will need the new key to come back in.
          </p>
          <form onSubmit={handleRekeySubmit} noValidate>
            <label htmlFor="settings-current-key">Current house key</label>
            <input
              id="settings-current-key"
              name="currentKey"
              autoComplete="off"
              spellCheck={false}
              placeholder="13A4-B82F"
              value={currentKey}
              disabled={confirming}
              onChange={(e) => setCurrentKey(e.target.value)}
            />
            <HouseKeyField
              id="settings-new-key"
              label="New house key"
              value={newKey}
              onChange={(value) => {
                setNewKey(value);
                setConfirming(false);
              }}
              copy={copy}
              randomFill={randomFill}
            />
            {keyError && (
              <p className="auth-error" role="alert">
                {keyError}
              </p>
            )}
            {changedKey !== null && (
              <p className="auth-success" role="status">
                House key changed to {formatHouseKey(changedKey)}. Everyone else
                in this home was logged out.
              </p>
            )}
            {confirming ? (
              <div
                className="home-settings__confirm"
                role="group"
                aria-label="Confirm key change"
              >
                <p className="key-warning">{REKEY_CONFIRM_TEXT}</p>
                <div className="home-settings__confirm-actions">
                  <button
                    type="button"
                    onClick={() => void confirmRekey()}
                    disabled={rekeying}
                  >
                    {rekeying ? "Changing\u2026" : "Yes, change the key"}
                  </button>
                  <button
                    type="button"
                    className="link-button"
                    onClick={() => setConfirming(false)}
                    disabled={rekeying}
                  >
                    Cancel
                  </button>
                </div>
              </div>
            ) : (
              <button type="submit">Change key</button>
            )}
          </form>
        </section>
      </div>
    </section>
  );
}
