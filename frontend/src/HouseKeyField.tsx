import {
  formatHouseKey,
  generateHouseKey,
  groupHouseKeyInput,
  isValidHouseKey,
  normalizeHouseKey,
} from "./lib/format";
import type { KeyCopy } from "./useKeyCopy";

interface KeyCopyControlsProps {
  /** The canonical key to copy (copied in its grouped XXXX-XXXX form). */
  houseKey: string;
  copy: KeyCopy;
}

/** KeyCopyControls is the "Copy key" button with its copied / failed note.
 * The button is disabled until the key is a valid 8-character key. */
export function KeyCopyControls({ houseKey, copy }: KeyCopyControlsProps) {
  return (
    <>
      <button
        type="button"
        onClick={() => void copy.copy(formatHouseKey(houseKey))}
        disabled={!isValidHouseKey(houseKey)}
      >
        Copy key
      </button>
      {copy.status === "copied" ? (
        <p className="auth-success" role="status">
          Key copied.
        </p>
      ) : copy.status === "failed" ? (
        <p className="auth-error" role="alert">
          Couldn&rsquo;t copy the key. Write it down instead.
        </p>
      ) : null}
    </>
  );
}

interface HouseKeyFieldProps {
  /** The input's id; the hint's id is derived from it. */
  id: string;
  label: string;
  /** The key in canonical form (uppercase, no hyphen, at most 8 characters). */
  value: string;
  /** Receives the canonical form of whatever was typed or generated. */
  onChange: (canonical: string) => void;
  copy: KeyCopy;
  /** Random source for "Generate key"; defaults to crypto.getRandomValues. */
  randomFill?: (bytes: Uint8Array) => Uint8Array;
}

/**
 * HouseKeyField is the new-house-key input shared by create home (PR-G7) and
 * home settings (PR-H4): an input that displays the key grouped as
 * XXXX-XXXX, a "Generate key" button, the format hint, and the
 * write-it-down notice with "Copy key". Changing the key clears the copy
 * status.
 */
export function HouseKeyField({
  id,
  label,
  value,
  onChange,
  copy,
  randomFill,
}: HouseKeyFieldProps) {
  const hintId = `${id}-hint`;
  function update(raw: string) {
    onChange(normalizeHouseKey(raw).slice(0, 8));
    copy.reset();
  }
  return (
    <>
      <label htmlFor={id}>{label}</label>
      <div className="key-row">
        <input
          id={id}
          name="key"
          autoComplete="off"
          spellCheck={false}
          placeholder="13A4-B82F"
          aria-describedby={hintId}
          value={groupHouseKeyInput(value)}
          onChange={(e) => update(e.target.value)}
        />
        <button
          type="button"
          onClick={() => update(generateHouseKey(randomFill))}
        >
          Generate key
        </button>
      </div>
      <p id={hintId} className="key-hint">
        8 characters, 0&ndash;9 and A&ndash;F.
      </p>
      <div className="key-reveal">
        <p className="key-warning">
          Write this key down. It will not be shown again.
        </p>
        <KeyCopyControls houseKey={value} copy={copy} />
      </div>
    </>
  );
}
