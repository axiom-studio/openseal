/** Layout and small building blocks: Page, Header, Section, Card, Stat, Badge, Chip, Button, Empty. */
import { type ReactNode, useEffect, useId } from "react";
import { type Anchored, anchorFor } from "./anchor.ts";

/** The anchor a component renders: the given one, or one made from its id or label. */
export function useAnchor(kind: string, anchor: string | undefined, name?: string | number): string {
  const fallback = useId();
  return anchorFor(kind, anchor, name, fallback);
}

export function classes(...names: Array<string | false | null | undefined>): string {
  return names.filter(Boolean).join(" ");
}

const FONTS_URL = "https://fonts.googleapis.com/css2?family=Fredoka:wght@500;600&family=Nunito+Sans:opsz,wght@6..12,400;6..12,600;6..12,700&display=swap";

/** Loads the kit's fonts once, when a Page first renders. */
function useKitFonts(): void {
  useEffect(() => {
    if (typeof document === "undefined" || document.getElementById("sui-fonts")) return;
    const link = document.createElement("link");
    link.id = "sui-fonts";
    link.rel = "stylesheet";
    link.href = FONTS_URL;
    document.head.appendChild(link);
  }, []);
}

export interface PageProps extends Anchored {
  children: ReactNode;
  /** How wide the content may grow: "narrow" for reading, "wide" (default) for boards and tables, "full" for edge to edge. */
  width?: "narrow" | "wide" | "full";
}

/** The app's root: background, fonts, padding and the reading width. */
export function Page({ children, width = "wide", anchor }: PageProps) {
  useKitFonts();
  const name = anchor ?? "page";
  return <div className="sui-page" data-width={width} data-anchor={name}><div className="sui-page-inner">{children}</div></div>;
}

export interface HeaderProps extends Anchored {
  title: string;
  subtitle?: ReactNode;
  /** Buttons on the right, such as the main action. */
  actions?: ReactNode;
}

/** The app's title row. */
export function Header({ title, subtitle, actions, anchor }: HeaderProps) {
  const name = useAnchor("header", anchor, title);
  return (
    <header className="sui-header" data-anchor={name}>
      <div className="sui-header-text">
        <h1 className="sui-title">{title}</h1>
        {subtitle !== undefined && <p className="sui-subtitle">{subtitle}</p>}
      </div>
      {actions !== undefined && <div className="sui-actions">{actions}</div>}
    </header>
  );
}

export interface SectionProps extends Anchored {
  title?: string;
  /** Controls on the right of the title. */
  actions?: ReactNode;
  /** How children are placed: one under another (default), side by side wrapping, or an even grid. */
  layout?: "stack" | "row" | "grid";
  children: ReactNode;
}

/** A titled part of a page. */
export function Section({ title, actions, layout = "stack", children, anchor }: SectionProps) {
  const name = useAnchor("section", anchor, title);
  return (
    <section className="sui-section" data-anchor={name}>
      {(title !== undefined || actions !== undefined) && (
        <div className="sui-section-head">
          {title !== undefined && <h2 className="sui-section-title">{title}</h2>}
          {actions !== undefined && <div className="sui-actions">{actions}</div>}
        </div>
      )}
      <div className="sui-section-body" data-layout={layout}>{children}</div>
    </section>
  );
}

export interface CardProps extends Anchored {
  /** Names the card's anchor; usually the record's id. */
  id?: string | number;
  title?: ReactNode;
  subtitle?: ReactNode;
  /** Small text or badges along the card's bottom. */
  meta?: ReactNode;
  children?: ReactNode;
  /** Makes the whole card a control that opens the record. */
  onOpen?: () => void;
}

/** A floating card. With onOpen it is one large control; press Enter or click to open. */
export function Card({ id, title, subtitle, meta, children, onOpen, anchor }: CardProps) {
  const name = useAnchor("card", anchor, id ?? (typeof title === "string" ? title : undefined));
  const body = <CardBody title={title} subtitle={subtitle} meta={meta}>{children}</CardBody>;
  if (!onOpen) return <div className="sui-card" data-anchor={name}>{body}</div>;
  return <div className="sui-card" data-anchor={name} data-interactive="" {...pressable(onOpen)}>{body}</div>;
}

export function CardBody({ title, subtitle, meta, children }: Pick<CardProps, "title" | "subtitle" | "meta" | "children">) {
  return <>
    {title !== undefined && <div className="sui-card-title">{title}</div>}
    {subtitle !== undefined && <div className="sui-card-subtitle">{subtitle}</div>}
    {children}
    {meta !== undefined && <div className="sui-card-meta">{meta}</div>}
  </>;
}

/** Props that make a non-button element act as one, so it can hold other controls. */
export function pressable(onPress: () => void) {
  return {
    role: "button" as const,
    tabIndex: 0,
    onClick: (event: { target: EventTarget | null; currentTarget: EventTarget }) => {
      if (event.target !== event.currentTarget && insideControl(event.target, event.currentTarget)) return;
      onPress();
    },
    onKeyDown: (event: { key: string; target: EventTarget | null; currentTarget: EventTarget; preventDefault(): void }) => {
      if (event.target !== event.currentTarget || (event.key !== "Enter" && event.key !== " ")) return;
      event.preventDefault();
      onPress();
    },
  };
}

/** True when a click landed on a control nested inside the pressable element. */
function insideControl(target: EventTarget | null, container: EventTarget): boolean {
  let node = target as Element | null;
  while (node && node !== container) {
    if (node.matches?.("button, a, input, select, textarea, [role=button]")) return true;
    node = node.parentElement;
  }
  return false;
}

export type Tone = "neutral" | "primary" | "accent" | "success" | "warning" | "danger";

export interface StatProps extends Anchored {
  label: string;
  value: ReactNode;
  /** A short line under the value, such as the change since last week. */
  note?: ReactNode;
  /** Colours the note: up is good, down is bad, flat is neutral. */
  trend?: "up" | "down" | "flat";
}

/** One number with its label. Put several in `<Section layout="row">`. */
export function Stat({ label, value, note, trend, anchor }: StatProps) {
  const name = useAnchor("stat", anchor, label);
  return (
    <div className="sui-stat" data-anchor={name}>
      <div className="sui-stat-label">{label}</div>
      <div className="sui-stat-value">{value}</div>
      {note !== undefined && <div className="sui-stat-note" data-trend={trend}>{note}</div>}
    </div>
  );
}

export interface BadgeProps extends Anchored {
  children: ReactNode;
  tone?: Tone;
}

/** A small read-only label, such as a state. */
export function Badge({ children, tone = "neutral", anchor }: BadgeProps) {
  const name = useAnchor("badge", anchor, typeof children === "string" || typeof children === "number" ? children : undefined);
  return <span className="sui-badge" data-tone={tone} data-anchor={name}>{children}</span>;
}

export interface ChipProps extends Anchored {
  children: ReactNode;
  /** Shown before the label. */
  icon?: ReactNode;
  /** A chip with `selected` is a toggle: use it for filters. */
  selected?: boolean;
  onClick?: () => void;
  disabled?: boolean;
}

/** A pill for a choice or filter. Without onClick it is a plain label. */
export function Chip({ children, icon, selected, onClick, disabled, anchor }: ChipProps) {
  const name = useAnchor("chip", anchor, typeof children === "string" ? children : undefined);
  const content = <>{icon !== undefined && <span className="sui-icon">{icon}</span>}{children}</>;
  if (!onClick) return <span className="sui-chip" data-anchor={name} data-selected={selected ? "" : undefined}>{content}</span>;
  return <button type="button" className="sui-chip" data-anchor={name} aria-pressed={selected} disabled={disabled} onClick={onClick}>{content}</button>;
}

interface ButtonBase extends Anchored {
  /** primary: the one main action; soft: other actions; ghost: quiet actions in dense places. */
  variant?: "primary" | "soft" | "ghost";
  size?: "small" | "medium";
  onClick?: () => void;
  type?: "button" | "submit";
  disabled?: boolean;
  /** Shows the button as busy and stops further presses. */
  busy?: boolean;
}

/** A button has text, or is icon-only with a label for screen readers. */
export type ButtonProps = ButtonBase & (
  | { children: ReactNode; icon?: ReactNode; label?: string }
  | { children?: undefined; icon: ReactNode; label: string }
);

/** A pill button. */
export function Button({ children, variant = "soft", size = "medium", icon, onClick, type = "button", disabled, busy, label, anchor }: ButtonProps) {
  const name = useAnchor("button", anchor, label ?? (typeof children === "string" ? children : undefined));
  return (
    <button type={type} className="sui-button" data-variant={variant} data-size={size} data-anchor={name} aria-label={label} aria-busy={busy || undefined} disabled={disabled || busy} onClick={onClick}>
      {icon !== undefined && <span className="sui-icon">{icon}</span>}
      {children}
    </button>
  );
}

export interface EmptyProps extends Anchored {
  title: string;
  /** One or two sentences on what will appear here and how. */
  body?: ReactNode;
  icon?: ReactNode;
  /** Usually one primary Button that fills this space. */
  action?: ReactNode;
}

/** What a place shows before it has anything in it. */
export function Empty({ title, body, icon, action, anchor }: EmptyProps) {
  const name = useAnchor("empty", anchor, title);
  return (
    <div className="sui-empty" data-anchor={name}>
      {icon !== undefined && <div className="sui-empty-icon">{icon}</div>}
      <div className="sui-empty-title">{title}</div>
      {body !== undefined && <div className="sui-empty-body">{body}</div>}
      {action !== undefined && <div className="sui-empty-action">{action}</div>}
    </div>
  );
}
