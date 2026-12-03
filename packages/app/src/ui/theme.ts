/**
 * The space's look inside an app. The host sends a `theme.changed` event
 * when the frame loads and whenever the look or light/dark changes; the kit
 * puts its tokens on <html>, so every component and an app's own CSS using
 * `var(--seal-*)` follow. Without a host the defaults in ui.css stay.
 */
import { type ThemeChange, isEventMessage } from "../protocol.ts";

/** HelloSeal's default faces, used until a host names others. */
export const DEFAULT_FONTS_STYLESHEET = "https://fonts.googleapis.com/css2?family=Fredoka:wght@500;600&family=Nunito+Sans:opsz,wght@6..12,400;6..12,600;6..12,700&display=swap";

const FONTS_ID = "sui-fonts";
const TOKEN = /^--seal-[a-z0-9-]{1,48}$/;
const MAXIMUM_VALUE_LENGTH = 400;
const FONT_TOKENS = { body: "--seal-font", display: "--seal-display", mono: "--seal-mono" } as const;

/** Load a stylesheet of faces, replacing the one loaded before. Only Google Fonts are loaded. */
export function loadFonts(stylesheet: string, doc: Document = document): void {
  if (!stylesheet.startsWith("https://fonts.googleapis.com/")) return;
  let link = doc.getElementById(FONTS_ID) as HTMLLinkElement | null;
  if (link?.getAttribute("href") === stylesheet) return;
  if (!link) {
    link = doc.createElement("link");
    link.id = FONTS_ID;
    link.rel = "stylesheet";
    doc.head.appendChild(link);
  }
  link.href = stylesheet;
}

/** The default faces, unless a host already loaded the look's own. */
export function loadDefaultFonts(doc: Document = document): void {
  if (!doc.getElementById(FONTS_ID)) loadFonts(DEFAULT_FONTS_STYLESHEET, doc);
}

const usable = (value: unknown): value is string =>
  typeof value === "string" && value.trim() !== "" && value.length <= MAXIMUM_VALUE_LENGTH;

/** The `--seal-*` values a theme sets, fonts included; anything else is dropped. */
export function themeTokens(theme: ThemeChange): Record<string, string> {
  const tokens: Record<string, string> = {};
  for (const [name, value] of Object.entries(theme.tokens ?? {})) {
    if (TOKEN.test(name) && usable(value)) tokens[name] = value.trim();
  }
  for (const [face, name] of Object.entries(FONT_TOKENS)) {
    const value = theme.fonts?.[face as keyof typeof FONT_TOKENS];
    if (usable(value)) tokens[name] = value.trim();
  }
  return tokens;
}

let applied = new Set<string>();

/** Put a theme on the page: its scheme, its tokens on <html> and its faces. */
export function applyTheme(theme: ThemeChange, doc: Document = document): void {
  if (theme.scheme !== "light" && theme.scheme !== "dark") return;
  const root = doc.documentElement;
  const tokens = themeTokens(theme);
  for (const name of applied) if (!(name in tokens)) root.style.removeProperty(name);
  for (const [name, value] of Object.entries(tokens)) root.style.setProperty(name, value);
  applied = new Set(Object.keys(tokens));
  root.setAttribute("data-theme", theme.scheme);
  if (usable(theme.fonts?.stylesheet)) loadFonts(theme.fonts.stylesheet, doc);
}

let following = false;

/** Inside a host's frame, apply every theme the host sends. Called once when the kit loads. */
export function followHostTheme(): void {
  const win = (globalThis as { window?: Window }).window;
  if (following || !win || !win.parent || win.parent === win) return;
  following = true;
  win.addEventListener("message", event => {
    if (event.source !== win.parent || !isEventMessage(event.data) || event.data.event !== "theme.changed") return;
    applyTheme(event.data.data as ThemeChange, win.document);
  });
}
