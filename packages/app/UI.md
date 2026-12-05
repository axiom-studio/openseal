# @openseal/app/ui

Components that give an app HelloSeal's look and behaviour. Import them in
`src/App.tsx`; inside OpenSeal the page already has the components and their
styles. A self-hosted app also imports `@openseal/app/ui/styles.css` once.

```tsx
import { Page, Header, Section, Stat, Board, Sheet, Button, Badge } from "@openseal/app/ui";
```

Wrap the app in `Page`. Use the components for structure and add your own
TSX and CSS for anything they lack, using the `--seal-*` variables (below) so
it matches.

## Look

Inside OpenSeal the app takes the look of the space it is shown in: its
colours, fonts, corners and light or dark. The kit's components and every
`var(--seal-*)` follow it, and change with it. So:

- Colour, type and surfaces come only from kit components and `--seal-*`
  variables. Never hard-code a colour (`#2a72b5`, `rgb(…)`, `white`), a font
  family or a Google Fonts import: they break in other looks and in dark.
- No accent side stripes (a coloured `border-left` or inset shadow on a box,
  row or card) and no tinted callout boxes (an accent-washed panel with a
  stripe or icon). Selected things use a fill, colour or weight change. To set
  text apart, use `Note`.
- Text you, the Agent, write (an answer, summary, explanation, a run's
  `state.summary`, a row's notes) goes through `Markdown` or `Note`, never
  straight into JSX: printed raw, `**bold**` and `- ` bullets show as symbols.
- No glows, gradient blobs, coloured shadows or an icon in every box.

## Components

| Component | Key props |
| --- | --- |
| `Page` | `width?: "full" (default, fills the frame) \| "wide" (stops at 1200px) \| "narrow"` |
| `Header` | `title`, `subtitle?`, `actions?` |
| `Section` | `title?`, `actions?`, `layout?: "stack" \| "row" \| "grid"` |
| `Board<T>` | `columns: {id, title, hint?}[]`, `items: T[]`, `groupBy` (a string field of T), `card: item => {title, subtitle?, meta?, children?}`, `onOpen?(item)`, `onMove?(item, toColumn)`, `emptyColumn?` |
| `Card` | `id?`, `title?`, `subtitle?`, `meta?`, `children?`, `onOpen?()` |
| `Sheet` | `open`, `onClose()`, `title`, `subtitle?`, `actions?`, `id?`, `children` |
| `Tabs<Id>` | `tabs: {id, label, count?, content?}[]`, `value?`, `defaultValue?`, `onChange?(id)` |
| `Table<T>` | `columns: {key (a field of T), label, render?(row), align?: "start" \| "end", width?}[]`, `rows: T[]`, `onOpen?(row)`, `empty?` |
| `Timeline` | `entries: {id, title, time: string \| Date, body?, tone?}[]`, `onOpen?(entry)` |
| `Chart<T>` | `type: "line" \| "bar"`, `data: T[]`, `x` (a string, number or Date field), `series: {key (a number field), label, color?}[]`, `height?`, `formatValue?`, `formatX?`, `label?`, `empty?` |
| `Stat` | `label`, `value`, `note?`, `trend?: "up" \| "down" \| "flat"` |
| `Badge` | `children`, `tone?` |
| `Chip` | `children`, `icon?`, `selected?`, `onClick?`, `disabled?` |
| `Button` | `children` or `icon` + `label`, `variant?: "primary" \| "soft" \| "ghost"`, `size?: "small" \| "medium"`, `onClick?`, `type?`, `disabled?`, `busy?` |
| `Empty` | `title`, `body?`, `icon?`, `action?` |
| `Markdown` | `children`: text with Markdown (paragraphs, `#` headings, `-` and `1.` lists, `**bold**`, `*italic*`, `` `code` ``, `[links](https://…)`); HTML stays text, links open in a new tab |
| `Note` | `title?` (a short label such as "Answer"), `children` (text renders as Markdown) |
| `LiveBrowser` | `minHeight?` (pixels, default 360), `aspect?` (width ÷ height, default 16 / 10), `label?` |

`tone` is `"neutral" | "primary" | "accent" | "success" | "warning" | "danger"`.
Items, rows and entries need an `id`. Props are typed: a misspelt field, a
`groupBy` that is not a text field or a chart series that is not a number is a
type error.

**Anchors.** Every component takes `anchor` and renders it as `data-anchor`,
so people can comment on that place. Leave it out and one is made from the
component's id, title or fields, and for cards, rows, tabs and entries from
their `id`. Pass `anchor` when two components of one kind would otherwise get
the same name, such as two tables of the same fields.

## Patterns

**Items moving through stages: Board + Sheet.** Group records by their stage;
a card opens the record in a Sheet; dragging a card saves its new stage.

```tsx
const [open, setOpen] = useState<Entry | null>(null);
<Board columns={stages} items={entries} groupBy="stage"
  card={entry => ({ title: entry.name, subtitle: entry.place, meta: <Badge>{entry.when}</Badge> })}
  onOpen={setOpen} onMove={(entry, stage) => save({ ...entry, stage })} />
<Sheet open={open !== null} onClose={() => setOpen(null)} title={open?.name ?? ""} id={open?.id}
  actions={<Button variant="primary" onClick={next}>Next step</Button>}>…</Sheet>
```

**Records over time: Table or Timeline + Chart.** A chart of the trend above
the records themselves; a row or entry opens its Sheet.

```tsx
<Section title="Trend"><Chart type="line" data={readings} x="day" series={[{ key: "value", label: "Value" }]} /></Section>
<Section title="Readings"><Table rows={readings} columns={[{ key: "day", label: "Day" }, { key: "value", label: "Value", align: "end" }]} onOpen={setOpen} /></Section>
```

**Summary: a Stat row.** A few numbers at the top of the page.

```tsx
<Section layout="row">
  <Stat label="Open" value={12} />
  <Stat label="This week" value={5} note="+2 on last week" trend="up" />
</Section>
```

**Asking the Agent: Button + label.** A button that starts a run passes its
own text as the run's `label`, so the chat shows the press as one small row
("NSE Stock Board · Rebuild now") rather than the whole request.

```tsx
<Button variant="primary" busy={running} onClick={() => start({ message: "Rebuild the board from today's prices.", label: "Rebuild now" })}>Rebuild now</Button>
```

**The Agent's words: Note or Markdown.** An answer from `useRun`, or notes
kept in a row, shown as formatted text on the card surface.

```tsx
{state?.status === "completed" && state.summary && <Note title="Answer">{state.summary}</Note>}
<Sheet …><Markdown>{open?.notes ?? ""}</Markdown></Sheet>
```

**Empty state: Empty.** Say what will appear and offer the one action that
fills it.

```tsx
{items.length === 0
  ? <Empty title="Nothing here yet" body="Items you add appear here." action={<Button variant="primary" onClick={add}>Add one</Button>} />
  : <Board … />}
```

**Watching the Agent work: LiveBrowser next to what it works on.** When you
use the live browser for something the app shows (filling a form for a
record, checking out an order), put `LiveBrowser` right beside that thing,
such as in the record's Sheet under the button that asks you. The person
watches the browser there, can take control, and approves your next step
(such as Submit) under it. Until a browser runs it says "The browser opens
here when … starts it". Use one per screen; the browser shows in the one on
screen.

```tsx
<Sheet open={open !== null} onClose={() => setOpen(null)} title={open?.title ?? ""} id={open?.id}
  actions={<Button variant="primary" busy={running} onClick={() => start({ message: `Fill the application form for ${open!.title}.`, values: { id: open!.id }, label: "Fill the form" })}>Fill the form</Button>}>
  <Section title="Apply — fill the form"><LiveBrowser label="Your application" /></Section>
</Sheet>
```

## Behaviour

- Board cards, table rows and timeline entries open with a click, Enter or
  Space. Buttons inside a card work without opening it.
- `Sheet` is a floating side panel on wide screens and full screen under
  640px. It takes focus, keeps Tab inside, closes on Esc, the close button or
  a click outside, and returns focus where it was.
- Dragging between Board columns works with a mouse; on touch screens offer
  the move in the Sheet as well.
- `LiveBrowser` is an empty box to the app: HelloSeal draws the browser over
  it, outside the app, so the app never sees the page or what the person
  types. It follows the box as it scrolls, resizes or slides in a Sheet.
  Outside OpenSeal it stays empty.

- Right-click shows HelloSeal's menu ("Ask <Agent> about this", Copy,
  Reload app) anywhere the app does not open its own with `openMenu`. To
  name what a place is, so "Ask" means that thing, put `data-about` on your
  own element around it, in a few words (kit components do not take it):
  `<div data-about={`${job.title} · ${job.company}`}><Card … /></div>`. Text
  fields keep the browser's menu, and Shift + right-click always does.

## Tokens

All colours, fonts and shapes are CSS variables on `:root`, light and dark.
Inside OpenSeal the host sets them from the space's look and sets
`data-theme="light"` or `data-theme="dark"` on `<html>`; elsewhere they are
HelloSeal's default look and dark follows the system.

| Variable | Use |
| --- | --- |
| `--seal-font`, `--seal-display`, `--seal-mono`, `--seal-display-weight` | body text, headings and names, code; the heading weight |
| `--seal-primary`, `--seal-primary-hover`, `--seal-on-primary` | the main action and selected things |
| `--seal-accent`, `--seal-accent-soft`, `--seal-link` | the person's accent, links |
| `--seal-canvas`, `--seal-backdrop`, `--seal-surface`, `--seal-incoming`, `--seal-elevated` | page, behind panels, cards, quiet fills, floating panels |
| `--seal-text`, `--seal-muted`, `--seal-divider`, `--seal-edge` | text, secondary text, lines |
| `--seal-success`, `--seal-warning`, `--seal-danger` and `-soft` | states |
| `--seal-chart-1` … `--seal-chart-5` | series colours |
| `--seal-card`, `--seal-card-border`, `--seal-card-shadow` | a card's fill, border and shadow (use all three together) |
| `--seal-send`, `--seal-on-send` | the look's send colour and the text on it |
| `--seal-card-radius`, `--seal-tile-radius`, `--seal-chip-radius`, `--seal-float-radius`, `--seal-chip-border` | shapes |
| `--seal-card-image`, `--seal-float-shadow`, `--seal-shadow`, `--seal-control` | card texture, shadows, control height |
