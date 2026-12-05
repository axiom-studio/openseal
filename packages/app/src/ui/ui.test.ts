import assert from "node:assert/strict";
import { test } from "node:test";
import { anchorFor, childAnchor, slug } from "./anchor.ts";
import { groupItems, isMove } from "./board-columns.ts";
import { compactNumber, labelIndexes, linePath, niceTicks, scale, valueRange } from "./chart-scale.ts";
import { parseInline, parseMarkdown, safeHref } from "./markdown.ts";
import { intersect, slotFor } from "./browser-slot.ts";
import { fallbackMenu } from "./context-menu.ts";
import { themeTokens } from "./theme.ts";

test("anchors prefer the given name, then the id or label, then the position", () => {
  assert.equal(anchorFor("card", "lead-card", "x", ":r1:"), "lead-card");
  assert.equal(anchorFor("card", undefined, "Ünïcode  Title!", ":r1:"), "card-unicode-title");
  assert.equal(anchorFor("stat", undefined, 42, ":r1:"), "stat-42");
  assert.equal(anchorFor("board", undefined, undefined, ":r1:"), "board-r1");
  assert.equal(anchorFor("board", undefined, "!!", ""), "board-0");
  assert.equal(childAnchor("board-r1/column-open", "card", "Item 7"), "board-r1/column-open/card-item-7");
  assert.ok(slug("x".repeat(100)).length <= 48);
});

test("a board groups items by column and keeps unknown ones apart", () => {
  const columns = [{ id: "new", title: "New" }, { id: "done", title: "Done" }];
  const items = [{ id: 1, state: "new" }, { id: 2, state: "done" }, { id: 3, state: "new" }, { id: 4, state: "lost" }];
  const { byColumn, unplaced } = groupItems(columns, items, "state");
  assert.deepEqual(byColumn.get("new")?.map(item => item.id), [1, 3]);
  assert.deepEqual(byColumn.get("done")?.map(item => item.id), [2]);
  assert.deepEqual(unplaced.map(item => item.id), [4]);
  assert.equal(isMove(items[0], "state", "new"), false);
  assert.equal(isMove(items[0], "state", "done"), true);
});

test("chart ticks are round and cover the values", () => {
  assert.deepEqual(niceTicks(0, 87), [0, 25, 50, 75, 100]);
  assert.deepEqual(niceTicks(3.1, 3.9), [3, 3.2, 3.4, 3.6, 3.8, 4]);
  assert.deepEqual(niceTicks(5, 5), [2, 4, 6, 8]);
  assert.deepEqual(valueRange([4, 9, Number.NaN], true), [0, 9]);
  assert.deepEqual(valueRange([4, 9], false), [4, 9]);
  assert.deepEqual(valueRange([], false), [0, 1]);
});

test("chart paths break at missing values and labels never crowd", () => {
  const y = scale([0, 10], [100, 0]);
  assert.equal(y(5), 50);
  assert.equal(linePath([[0, y(0)], [10, y(10)], null, [30, 5]]), "M0,100L10,0M30,5");
  assert.deepEqual(labelIndexes(5, 10), [0, 1, 2, 3, 4]);
  assert.deepEqual(labelIndexes(30, 6), [0, 5, 10, 15, 20, 25, 29]);
  assert.deepEqual(labelIndexes(0, 6), []);
  assert.equal(compactNumber(12_500), "12.5k");
  assert.equal(compactNumber(2_000_000), "2M");
  assert.equal(compactNumber(0.125), "0.13");
});

test("markdown reads an Agent's answer into paragraphs, lists and inline marks", () => {
  const blocks = parseMarkdown("### Answer\nThree **strong** fits:\n- First *one*\n  continued\n- Second with `code`\n\n1. a\n2. b\n\n<b>raw</b> stays text");
  assert.deepEqual(blocks.map(block => block.type), ["heading", "paragraph", "list", "list", "paragraph"]);
  assert.deepEqual(blocks[1], { type: "paragraph", children: [{ type: "text", text: "Three " }, { type: "strong", children: [{ type: "text", text: "strong" }] }, { type: "text", text: " fits:" }] });
  const list = blocks[2];
  assert.ok(list.type === "list" && !list.ordered && list.items.length === 2);
  assert.deepEqual(list.items[0], [{ type: "text", text: "First " }, { type: "em", children: [{ type: "text", text: "one" }] }, { type: "text", text: " continued" }]);
  assert.deepEqual(list.items[1][1], { type: "code", text: "code" });
  assert.ok(blocks[3].type === "list" && blocks[3].ordered && blocks[3].start === 1);
  assert.deepEqual(blocks[4], { type: "paragraph", children: [{ type: "text", text: "<b>raw</b> stays text" }] });
  assert.deepEqual(parseMarkdown("```\n**not bold**\n```"), [{ type: "code", text: "**not bold**" }]);
});

test("markdown links open only web and mail addresses", () => {
  assert.deepEqual(parseInline("[site](https://example.com) and [bad](javascript:void)"), [
    { type: "link", href: "https://example.com", children: [{ type: "text", text: "site" }] },
    { type: "text", text: " and bad" },
  ]);
  assert.equal(safeHref("mailto:a@b.c"), "mailto:a@b.c");
  assert.equal(safeHref("data:text/html,x"), undefined);
  assert.deepEqual(parseInline("see https://example.com/a."), [{ type: "text", text: "see " }, { type: "link", href: "https://example.com/a", children: [{ type: "text", text: "https://example.com/a" }] }, { type: "text", text: "." }]);
  assert.deepEqual(parseInline("snake_case_name stays"), [{ type: "text", text: "snake_case_name stays" }]);
});

test("a host theme sets only --seal-* tokens and the fonts", () => {
  assert.deepEqual(themeTokens({
    scheme: "dark",
    tokens: { "--seal-primary": " #111418 ", "--look-primary": "#000", "color": "red", "--seal-card-image": "", "--seal-long": "x".repeat(401) },
    fonts: { body: "\"IBM Plex Sans\", sans-serif", display: "", stylesheet: "https://fonts.googleapis.com/css2?family=IBM+Plex+Sans" },
  }), { "--seal-primary": "#111418", "--seal-font": "\"IBM Plex Sans\", sans-serif" });
});

test("a browser slot is whole pixels and shows only the part inside its clipping ancestors and the viewport", () => {
  const viewport = { width: 800, height: 600 };
  assert.deepEqual(slotFor("b", { x: 10.4, y: 20.6, width: 300.2, height: 200 }, [], viewport),
    { id: "b", rect: { x: 10, y: 21, width: 300, height: 200 }, clip: { x: 10, y: 21, width: 300, height: 200 }, visible: true });
  assert.equal(slotFor("b", { x: 0, y: 0, width: 0, height: 0 }, [], viewport).visible, false);
  assert.equal(slotFor("b", { x: 0, y: 700, width: 300, height: 200 }, [], viewport).visible, false);
  // Scrolled up under a Sheet's header: only the part below the body's top edge shows.
  const sheetBody = { x: 0, y: 100, width: 480, height: 400 };
  assert.deepEqual(slotFor("b", { x: 20, y: 40, width: 300, height: 200 }, [sheetBody], viewport).clip, { x: 20, y: 100, width: 300, height: 140 });
  assert.equal(slotFor("b", { x: 20, y: -150, width: 300, height: 200 }, [sheetBody], viewport).visible, false);
  assert.deepEqual(intersect({ x: 0, y: 0, width: 10, height: 10 }, { x: 20, y: 0, width: 5, height: 5 }), { x: 20, y: 0, width: 0, height: 5 });
});

test("the page-wide menu names what was clicked and leaves form fields and handled clicks alone", () => {
  const element = (matches: Record<string, string | null>) => ({
    closest: (selector: string) => {
      const key = Object.keys(matches).find(part => selector.includes(part));
      return key ? { closest: () => null, getAttribute: () => matches[key] } : null;
    },
    getAttribute: () => null,
  });
  const event = (target: unknown, extra: object = {}) => ({ clientX: 0, clientY: 0, target, preventDefault() {}, ...extra });
  assert.deepEqual(fallbackMenu(event(element({ "[data-about]": " Monzo · Backend " }))), { about: "Monzo · Backend" });
  assert.deepEqual(fallbackMenu(event({ parentElement: element({}) })), {});
  assert.equal(fallbackMenu(event(element({ textarea: null }))), undefined);
  assert.equal(fallbackMenu(event(element({}), { defaultPrevented: true })), undefined);
  assert.equal(fallbackMenu(event(element({}), { shiftKey: true })), undefined);
});
