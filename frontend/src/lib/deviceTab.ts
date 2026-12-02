/**
 * The remembered right-column device (PR-H5): which of the answering machine
 * and the phone book the member last chose in this browser. A missing,
 * unknown, or unavailable store yields no remembered choice.
 */
export type SideDevice = "machine" | "phonebook";

const STORAGE_KEY = "partyline.deviceTab";

/** recallDeviceTab returns the remembered device, or null when none is stored
 * or storage is unavailable. */
export function recallDeviceTab(): SideDevice | null {
  try {
    const value = window.localStorage.getItem(STORAGE_KEY);
    return value === "machine" || value === "phonebook" ? value : null;
  } catch {
    return null;
  }
}

/** rememberDeviceTab stores the member's choice. Storage errors are swallowed
 * so the tabs still work without persistence. */
export function rememberDeviceTab(device: SideDevice): void {
  try {
    window.localStorage.setItem(STORAGE_KEY, device);
  } catch {
    // Non-fatal: the choice just isn't remembered.
  }
}

/** The tab element id for a device tab ("phone", "machine", "phonebook"). */
export function deviceTabId(id: string): string {
  return `device-tab-${id}`;
}

/** The tab panel element id for a device tab. */
export function devicePanelId(id: string): string {
  return `device-panel-${id}`;
}
