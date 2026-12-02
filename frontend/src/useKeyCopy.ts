import { useCallback, useState } from "react";

/** Copies text to the clipboard. Injectable so tests can assert the copy
 * without a real clipboard. */
export type CopyText = (text: string) => Promise<void>;

/** The browser clipboard writer. */
export const defaultCopyText: CopyText = (text) =>
  navigator.clipboard.writeText(text);

/** Where the last "Copy key" attempt stands. */
export type CopyStatus = "idle" | "copied" | "failed";

/** The copy-to-clipboard state shared by the house key field and the screens
 * that show the key (create home, home settings). */
export interface KeyCopy {
  status: CopyStatus;
  /** Copies text and records whether it worked. */
  copy: (text: string) => Promise<void>;
  /** Clears the status, e.g. when the key changes. */
  reset: () => void;
}

/** useKeyCopy holds the "Copy key" status so a screen can keep it across its
 * form and result views. */
export function useKeyCopy(copyText: CopyText = defaultCopyText): KeyCopy {
  const [status, setStatus] = useState<CopyStatus>("idle");
  const copy = useCallback(
    async (text: string) => {
      try {
        await copyText(text);
        setStatus("copied");
      } catch {
        setStatus("failed");
      }
    },
    [copyText],
  );
  const reset = useCallback(() => setStatus("idle"), []);
  return { status, copy, reset };
}
