/**
 * The app's side of a LiveBrowser slot: where the box is, told to the host,
 * and whether the host has a browser running, as the host last said.
 */
import { type BrowserSlot, type BrowserState, type NoticeMessage, PROTOCOL_VERSION, type SlotRect, isEventMessage } from "../protocol.ts";

export const INACTIVE: BrowserState = { active: false, agent: "" };
let state = INACTIVE;
const listeners = new Set<() => void>();
let following = false;

export const hostWindow = (): Window | undefined => {
  const win = (globalThis as { window?: Window }).window;
  return win && win.parent && win.parent !== win ? win : undefined;
};

/** Keeps the latest browser state the host sent. Only inside a host's frame. */
function followHostBrowser(): void {
  const win = hostWindow();
  if (following || !win) return;
  following = true;
  win.addEventListener("message", event => {
    if (event.source !== win.parent || !isEventMessage(event.data) || event.data.event !== "browser.changed") return;
    const next = event.data.data as BrowserState;
    state = { active: next.active === true, agent: typeof next.agent === "string" ? next.agent.slice(0, 80) : "" };
    for (const listener of listeners) listener();
  });
}

export function subscribe(listener: () => void): () => void {
  followHostBrowser();
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function tellHost(slot: BrowserSlot): void {
  const message: NoticeMessage<"browser.slot"> = { kind: "openseal-app-notice", version: PROTOCOL_VERSION, notice: "browser.slot", data: slot };
  hostWindow()?.parent.postMessage(message, "*");
}

/** The box as the host is told it: whole pixels, and visible when any of it is inside the viewport. */
export function slotFor(id: string, box: SlotRect, viewport: { width: number; height: number }): BrowserSlot {
  const rect = { x: Math.round(box.x), y: Math.round(box.y), width: Math.round(box.width), height: Math.round(box.height) };
  const visible = rect.width > 0 && rect.height > 0 && rect.x < viewport.width && rect.y < viewport.height && rect.x + rect.width > 0 && rect.y + rect.height > 0;
  return { id, rect, visible };
}

/** How many animation frames to keep measuring after a change, so a sliding Sheet is followed to rest. */
export const SETTLE_FRAMES = 12;

/** The latest browser state the host sent. */
export const browserState = (): BrowserState => state;
