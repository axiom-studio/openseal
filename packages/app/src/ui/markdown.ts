/**
 * A small, safe Markdown reader for text an Agent writes: paragraphs,
 * headings, lists, code, bold, italic, inline code and links. It never
 * produces HTML; Markdown.tsx renders the result as React elements, so raw
 * HTML in the text stays text.
 */

export type Inline =
  | { type: "text"; text: string }
  | { type: "strong" | "em"; children: Inline[] }
  | { type: "code"; text: string }
  | { type: "link"; href: string; children: Inline[] };

export type Block =
  | { type: "paragraph"; children: Inline[] }
  | { type: "heading"; level: 1 | 2; children: Inline[] }
  | { type: "list"; ordered: boolean; start: number; items: Inline[][] }
  | { type: "code"; text: string };

/** Only web and mail links open; anything else (javascript:, data:) stays text. */
export function safeHref(href: string): string | undefined {
  const value = href.trim();
  return /^(https?:\/\/|mailto:)/i.test(value) ? value : undefined;
}

const INLINE = new RegExp([
  "`(?<code>[^`]+)`",
  "\\[(?<label>[^\\]]+)\\]\\((?<href>[^)\\s]+)\\)",
  "\\*\\*(?<strong>.+?)\\*\\*",
  "(?<![\\w])__(?<strong2>.+?)__(?![\\w])",
  "\\*(?<em>[^\\s*](?:.*?[^\\s*])?)\\*",
  "(?<![\\w])_(?<em2>[^\\s_](?:.*?[^\\s_])?)_(?![\\w])",
  "(?<url>https?:\\/\\/[^\\s<>()]*[^\\s<>().,;:!?'\"])",
].join("|"), "g");

export function parseInline(text: string): Inline[] {
  const out: Inline[] = [];
  const push = (value: string) => {
    if (!value) return;
    const last = out[out.length - 1];
    if (last?.type === "text") last.text += value;
    else out.push({ type: "text", text: value });
  };
  let at = 0;
  for (const match of text.matchAll(INLINE)) {
    const groups = match.groups ?? {};
    const index = match.index ?? 0;
    push(text.slice(at, index));
    at = index + match[0].length;
    if (groups.code !== undefined) out.push({ type: "code", text: groups.code });
    else if (groups.label !== undefined) {
      const href = safeHref(groups.href ?? "");
      if (href) out.push({ type: "link", href, children: parseInline(groups.label) });
      else for (const part of parseInline(groups.label)) {
        if (part.type === "text") push(part.text);
        else out.push(part);
      }
    } else if (groups.strong !== undefined || groups.strong2 !== undefined) out.push({ type: "strong", children: parseInline(groups.strong ?? groups.strong2 ?? "") });
    else if (groups.em !== undefined || groups.em2 !== undefined) out.push({ type: "em", children: parseInline(groups.em ?? groups.em2 ?? "") });
    else if (groups.url !== undefined) out.push({ type: "link", href: groups.url, children: [{ type: "text", text: groups.url }] });
  }
  push(text.slice(at));
  return out;
}

const FENCE = /^\s{0,3}(```|~~~)/;
const HEADING = /^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$/;
const ITEM = /^\s{0,3}(?:([-*+])|(\d{1,9})[.)])\s+(.*)$/;

export function parseMarkdown(source: string): Block[] {
  const blocks: Block[] = [];
  const lines = String(source ?? "").replace(/\r\n?/g, "\n").split("\n");
  let paragraph: string[] = [];
  let list: { ordered: boolean; start: number; items: string[] } | undefined;
  const flushParagraph = () => {
    if (paragraph.length) blocks.push({ type: "paragraph", children: parseInline(paragraph.join(" ")) });
    paragraph = [];
  };
  const flushList = () => {
    if (list) blocks.push({ type: "list", ordered: list.ordered, start: list.start, items: list.items.map(parseInline) });
    list = undefined;
  };
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index];
    if (!line.trim()) { flushParagraph(); flushList(); continue; }
    const fence = FENCE.exec(line);
    if (fence) {
      flushParagraph(); flushList();
      const code: string[] = [];
      while (++index < lines.length && !lines[index].trimStart().startsWith(fence[1])) code.push(lines[index]);
      blocks.push({ type: "code", text: code.join("\n") });
      continue;
    }
    const heading = HEADING.exec(line);
    if (heading) {
      flushParagraph(); flushList();
      blocks.push({ type: "heading", level: heading[1].length <= 2 ? 1 : 2, children: parseInline(heading[2]) });
      continue;
    }
    const item = ITEM.exec(line);
    if (item) {
      flushParagraph();
      const ordered = item[2] !== undefined;
      if (list && list.ordered !== ordered) flushList();
      if (!list) list = { ordered, start: ordered ? Number(item[2]) : 1, items: [] };
      list.items.push(item[3].trim());
      continue;
    }
    if (list && /^\s+/.test(line)) { list.items[list.items.length - 1] += " " + line.trim(); continue; }
    flushList();
    paragraph.push(line.trim());
  }
  flushParagraph(); flushList();
  return blocks;
}
