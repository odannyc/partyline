import { useRef, type KeyboardEvent } from "react";
import { devicePanelId, deviceTabId } from "./lib/deviceTab";

/** One tab in the device tablist. */
export interface DeviceTab<T extends string> {
  /** The device this tab shows; also forms the tab and panel ids. */
  id: T;
  /** The visible label, e.g. "Phone book". */
  label: string;
  /** The badge: a number of unplayed messages, true for a badge without a
   * number (messages waiting, count not loaded yet), or absent for none. */
  badge?: number | true;
}

interface DeviceTabsProps<T extends string> {
  tabs: DeviceTab<T>[];
  selected: T;
  /** Called with the chosen tab, by click or by arrow keys. */
  onSelect: (id: T) => void;
  /** "folder" for the wide right column, "bottom" for the narrow tab bar. */
  variant: "folder" | "bottom";
}

/** The tab's accessible name: its label plus the badge, e.g.
 * "Answering machine, 2 new". */
function accessibleName(tab: DeviceTab<string>): string {
  if (tab.badge === undefined) {
    return tab.label;
  }
  return tab.badge === true
    ? `${tab.label}, new messages`
    : `${tab.label}, ${tab.badge} new`;
}

/**
 * DeviceTabs is the tablist that picks which device shows (PR-H5): folder tabs
 * on top of the right column on wide screens, a bottom tab bar on narrow ones.
 * It follows the WAI-ARIA tabs pattern with automatic activation: one tab stop
 * (roving tabIndex), and Left/Right/Home/End move to and select a tab. The
 * panels are rendered by the parent with devicePanelId / deviceTabId from
 * lib/deviceTab.
 */
export function DeviceTabs<T extends string>({
  tabs,
  selected,
  onSelect,
  variant,
}: DeviceTabsProps<T>) {
  const tabRefs = useRef(new Map<T, HTMLButtonElement>());

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const current = tabs.findIndex((t) => t.id === selected);
    let next: number;
    switch (event.key) {
      case "ArrowRight":
        next = (current + 1) % tabs.length;
        break;
      case "ArrowLeft":
        next = (current - 1 + tabs.length) % tabs.length;
        break;
      case "Home":
        next = 0;
        break;
      case "End":
        next = tabs.length - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    const id = tabs[next].id;
    onSelect(id);
    tabRefs.current.get(id)?.focus();
  };

  return (
    <div
      role="tablist"
      aria-label="Devices"
      className={`device-tabs device-tabs--${variant}`}
      onKeyDown={onKeyDown}
    >
      {tabs.map((tab) => {
        const isSelected = tab.id === selected;
        return (
          <button
            key={tab.id}
            ref={(el) => {
              if (el) {
                tabRefs.current.set(tab.id, el);
              } else {
                tabRefs.current.delete(tab.id);
              }
            }}
            type="button"
            role="tab"
            id={deviceTabId(tab.id)}
            aria-selected={isSelected}
            aria-controls={devicePanelId(tab.id)}
            aria-label={accessibleName(tab)}
            tabIndex={isSelected ? 0 : -1}
            className="device-tab"
            onClick={() => onSelect(tab.id)}
          >
            <span className="device-tab__label">{tab.label}</span>
            {tab.badge !== undefined && (
              <span
                className={`device-tab__badge${
                  tab.badge === true ? " device-tab__badge--dot" : ""
                }`}
                aria-hidden="true"
                data-testid={`device-tab-badge-${tab.id}`}
              >
                {tab.badge === true ? "" : Math.min(tab.badge, 99)}
              </span>
            )}
          </button>
        );
      })}
    </div>
  );
}
