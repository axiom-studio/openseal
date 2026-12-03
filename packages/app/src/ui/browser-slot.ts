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

/** The overlap of two boxes, empty (zero size) when they do not meet. */
export function intersect(a: SlotRect, b: SlotRect): SlotRect {
  const x = Math.max(a.x, b.x), y = Math.max(a.y, b.y);
  const right = Math.min(a.x + a.width, b.x + b.width), bottom = Math.min(a.y + a.height, b.y + b.height);
  return { x, y, width: Math.max(0, right - x), height: Math.max(0, bottom - y) };
}

const whole = (box: SlotRect): SlotRect => ({ x: Math.round(box.x), y: Math.round(box.y), width: Math.round(box.width), height: Math.round(box.height) });

/**
 * The box as the host is told it, in whole pixels: the box itself and the
 * part of it that shows (cut by the clipping ancestors' boxes and the
 * viewport). Visible when any of it shows.
 */
export function slotFor(id: string, box: SlotRect, clips: SlotRect[], viewport: { width: number; height: number }): BrowserSlot {
  let shown = intersect(box, { x: 0, y: 0, width: viewport.width, height: viewport.height });
  for (const clip of clips) shown = intersect(shown, clip);
  const clip = whole(shown);
  return { id, rect: whole(box), clip, visible: clip.width > 0 && clip.height > 0 };
}

const CLIPPING = /^(auto|scroll|hidden|clip|overlay)$/;

/** The padding boxes of the element's ancestors that cut off what overflows them, such as a Sheet's scrolling body. */
export function clippingBoxes(element: Element): SlotRect[] {
  const boxes: SlotRect[] = [];
  const root = element.ownerDocument.documentElement;
  for (let node = element.parentElement; node && node !== root && node !== element.ownerDocument.body; node = node.parentElement) {
    const style = getComputedStyle(node);
    if (!CLIPPING.test(style.overflowX) && !CLIPPING.test(style.overflowY)) continue;
    const rect = node.getBoundingClientRect();
    const box = { x: rect.left + node.clientLeft, y: rect.top + node.clientTop, width: node.clientWidth, height: node.clientHeight };
    // A clip on one axis only leaves the other open.
    boxes.push({
      x: CLIPPING.test(style.overflowX) ? box.x : -1e6, width: CLIPPING.test(style.overflowX) ? box.width : 2e6,
      y: CLIPPING.test(style.overflowY) ? box.y : -1e6, height: CLIPPING.test(style.overflowY) ? box.height : 2e6,
    });
  }
  return boxes;
}

/** How many animation frames to keep measuring after a change, so a sliding Sheet is followed to rest. */
export const SETTLE_FRAMES = 12;

/** The latest browser state the host sent. */
export const browserState = (): BrowserState => state;
