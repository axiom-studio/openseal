/** Sheet: a record's details over the page. A side panel on wide screens, full screen under 640px. */
import { type ReactNode, useEffect, useRef } from "react";
import type { Anchored } from "./anchor.ts";
import { useAnchor } from "./basics.tsx";

export interface SheetProps extends Anchored {
  /** Whether the sheet shows. Keep the open record in state and pass `open={record !== null}`. */
  open: boolean;
  /** Called on Esc, the close button and a click outside. */
  onClose: () => void;
  title: string;
  subtitle?: ReactNode;
  /** Buttons in the sheet's footer, such as the record's actions. */
  actions?: ReactNode;
  children?: ReactNode;
  /** Names the anchor; usually the open record's id. */
  id?: string | number;
}

const FOCUSABLE = "a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex='-1'])";

/** Details of one record. Focus moves into the sheet, stays there, and returns where it was on close. */
export function Sheet({ open, onClose, title, subtitle, actions, children, id, anchor }: SheetProps) {
  const name = useAnchor("sheet", anchor, id ?? title);
  const panel = useRef<HTMLDivElement>(null);
  const close = useRef(onClose);
  close.current = onClose;

  useEffect(() => {
    if (!open) return;
    const returnTo = document.activeElement as HTMLElement | null;
    panel.current?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        close.current();
      } else if (event.key === "Tab" && panel.current) {
        keepFocusInside(panel.current, event);
      }
    };
    document.addEventListener("keydown", onKey);
    const overflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.removeEventListener("keydown", onKey);
      document.body.style.overflow = overflow;
      if (returnTo?.isConnected) returnTo.focus();
    };
  }, [open]);

  if (!open) return null;
  const titleId = `${name}-title`;
  return (
    <div className="sui-sheet-layer">
      <div className="sui-sheet-scrim" onClick={() => close.current()} />
      <div ref={panel} className="sui-sheet" role="dialog" aria-modal="true" aria-labelledby={titleId} tabIndex={-1} data-anchor={name}>
        <header className="sui-sheet-head">
          <div className="sui-sheet-heading">
            <h2 id={titleId} className="sui-sheet-title">{title}</h2>
            {subtitle !== undefined && <div className="sui-subtitle">{subtitle}</div>}
          </div>
          <button type="button" className="sui-button sui-sheet-close" data-variant="ghost" aria-label="Close" onClick={() => close.current()}>
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18" /></svg>
          </button>
        </header>
        <div className="sui-sheet-body">{children}</div>
        {actions !== undefined && <footer className="sui-sheet-foot">{actions}</footer>}
      </div>
    </div>
  );
}

/** Wraps Tab from the last control to the first, and Shift+Tab the other way. */
function keepFocusInside(container: HTMLElement, event: KeyboardEvent): void {
  const controls = Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE));
  if (controls.length === 0) {
    event.preventDefault();
    container.focus();
    return;
  }
  const first = controls[0];
  const last = controls[controls.length - 1];
  const active = document.activeElement;
  if (event.shiftKey && (active === first || active === container)) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && active === last) {
    event.preventDefault();
    first.focus();
  }
}
