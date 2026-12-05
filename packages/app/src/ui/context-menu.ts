/**
 * HelloSeal's right-click menu for any place in a kit app that does not
 * open its own: "Ask <Agent> about this", Copy and Reload app. An element
 * names what it is with data-about="…", which the Agent is asked about.
 */
import { type MenuEvent, openMenu } from "../index.ts";

/** Where the browser's menu stays, for spelling, paste and the like. */
const EDITABLE = "input, textarea, select, [contenteditable]:not([contenteditable=\"false\"])";

interface Located { closest(selector: string): Located | null; getAttribute(name: string): string | null }

const located = (target: unknown): Located | undefined => {
  const node = target as { closest?: unknown; parentElement?: unknown } | null | undefined;
  if (typeof node?.closest === "function") return node as unknown as Located;
  // A text node: start from its element.
  const parent = node?.parentElement as { closest?: unknown } | null | undefined;
  return typeof parent?.closest === "function" ? parent as unknown as Located : undefined;
};

/** What the page-wide menu asks the host for, or undefined to leave the event to the browser. */
export function fallbackMenu(event: MenuEvent & { defaultPrevented?: boolean }): { about?: string } | undefined {
  if (event.defaultPrevented || event.shiftKey) return undefined;
  const target = located(event.target);
  if (target?.closest(EDITABLE)) return undefined;
  const about = target?.closest("[data-about]")?.getAttribute("data-about")?.trim();
  return about ? { about } : {};
}

let following = false;

/** Inside a host's frame, show the host's menu wherever the app did not. Called once when the kit loads. */
export function followContextMenus(): void {
  const win = (globalThis as { window?: Window }).window;
  if (following || !win || !win.parent || win.parent === win) return;
  following = true;
  // Bubble phase, so an app's own onContextMenu runs first and its preventDefault wins.
  win.document.addEventListener("contextmenu", event => {
    const options = fallbackMenu(event);
    if (options) openMenu(event, [], options).catch(() => undefined);
  });
}
