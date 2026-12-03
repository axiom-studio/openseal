/**
 * LiveBrowser: where the Agent's live browser shows inside the app. The kit
 * draws an empty box and tells the host where it is; the host draws its own
 * viewer over the box, outside the app's frame, so the app never receives
 * the stream or the person's input.
 */
import { useEffect, useId, useRef, useSyncExternalStore } from "react";
import type { Anchored } from "./anchor.ts";
import { useAnchor } from "./basics.tsx";
import { INACTIVE, SETTLE_FRAMES, browserState, hostWindow, clippingBoxes, slotFor, subscribe, tellHost } from "./browser-slot.ts";

export interface LiveBrowserProps extends Anchored {
  /** The smallest height in pixels. Default 360. */
  minHeight?: number;
  /** Width divided by height, such as 16 / 10 (the default). The box keeps this shape and is never shorter than minHeight. */
  aspect?: number;
  /** A short caption above the browser, such as "Filling the form". */
  label?: string;
}

/** The Agent's live browser, in this place of the app. Inside OpenSeal only; elsewhere it stays empty. */
export function LiveBrowser({ minHeight = 360, aspect = 16 / 10, label, anchor }: LiveBrowserProps) {
  const name = useAnchor("browser", anchor, label);
  const id = useId();
  const box = useRef<HTMLDivElement>(null);
  const browser = useSyncExternalStore(subscribe, browserState, () => INACTIVE);

  useEffect(() => {
    const element = box.current;
    if (!element || !hostWindow()) return;
    let last = "", frame = 0, still = 0;
    const measure = () => {
      const rect = element.getBoundingClientRect();
      const slot = slotFor(id, { x: rect.left, y: rect.top, width: rect.width, height: rect.height }, clippingBoxes(element), { width: window.innerWidth, height: window.innerHeight });
      const key = JSON.stringify(slot);
      if (key === last) return false;
      last = key;
      tellHost(slot);
      return true;
    };
    const tick = () => {
      frame = 0;
      still = measure() ? 0 : still + 1;
      if (still < SETTLE_FRAMES) frame = requestAnimationFrame(tick);
    };
    const schedule = () => { still = 0; if (!frame) frame = requestAnimationFrame(tick); };
    measure();
    schedule();
    const resized = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(schedule);
    resized?.observe(element);
    resized?.observe(document.documentElement);
    window.addEventListener("scroll", schedule, true);
    window.addEventListener("resize", schedule);
    document.addEventListener("transitionend", schedule, true);
    document.addEventListener("animationend", schedule, true);
    return () => {
      if (frame) cancelAnimationFrame(frame);
      resized?.disconnect();
      window.removeEventListener("scroll", schedule, true);
      window.removeEventListener("resize", schedule);
      document.removeEventListener("transitionend", schedule, true);
      document.removeEventListener("animationend", schedule, true);
      tellHost({ id, rect: null, visible: false });
    };
  }, [id]);

  return (
    <figure className="sui-browser" data-anchor={name}>
      {label !== undefined && <figcaption className="sui-browser-label">{label}</figcaption>}
      <div ref={box} className="sui-browser-slot" data-active={browser.active || undefined} role="region" aria-label={label ?? "Live browser"}
        style={{ minHeight, aspectRatio: aspect > 0 ? String(aspect) : undefined }}>
        {!browser.active && <p className="sui-browser-empty">The browser opens here when {browser.agent || "the Agent"} starts it.</p>}
      </div>
    </figure>
  );
}
