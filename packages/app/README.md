# @openseal/app

What an OpenSeal app imports to work with its Agent: start runs and routines,
follow their progress, and read and write the app's database.

```tsx
import { db } from "@openseal/app";
import { useQuery, useRun } from "@openseal/app/react";

export default function App() {
  const { start, running } = useRun();
  const { rows } = useQuery<{ id: number; title: string }>("SELECT id, title FROM item WHERE done = 0 ORDER BY id");
  return <>
    <button disabled={running} onClick={() => start({ message: "Find new items", values: { limit: 10 }, label: "Find more" })}>Find more</button>
    {rows.map(row => <p key={row.id} onClick={() => db.exec("UPDATE item SET done = 1 WHERE id = ?", [row.id])}>{row.title}</p>)}
  </>;
}
```

Without React: `runAgent`, `db.query`, `db.exec`, `watchQuery` and
`routine.run` from `@openseal/app`.

A run request is `{ message, values?, label? }`. `message` is the plain
sentence the Agent reads; `values` are typed inputs; `label` names what the
person pressed in a few words (at most 60 characters, usually the button's
text). The chat shows the request as one small row, the app's name and the
label, that opens to the full message and values; without a label it shows
the start of the message.

## Calls and meetings

An app can read the calls the person viewing it had with its Agent, and the
meetings the Agent joined for them, to list them or show a transcript. Both
are call sessions; `kind` (`"call"` or `"meeting"`), `title` and `platform`
say which.

```tsx
import { calls } from "@openseal/app";
import { useCallSessions, useTranscript } from "@openseal/app/react";

const { sessions, hasMore, loadMore } = useCallSessions();      // newest first
const { entries } = useTranscript(sessions[0]?.id ?? "");       // oldest first
```

- `calls.list({ cursor?, limit? })` resolves with `{ sessions, nextCursor? }`.
  A session has its times, status and, once ended, `summary` with the number
  of turns and replies, the duration and an optional one-line `outcome`.
- `calls.transcript(callSessionId, { afterSequence?, limit? })` resolves with
  `{ session, entries, nextAfterSequence? }`. An entry is a person's turn or
  the Agent's reply: `role`, `speakerLabel` (empty when the speaker is
  unknown), `text`, `at`, `provisional` while a turn is still being said, and
  `heardCharacters` on a reply the listener cut off.
- Pages hold at most `MAXIMUM_CALLS_PAGE` (50) items.

## The app's database

Each app has a SQLite database for every person who uses it. Its tables come
from `schema.sql` at the top of the app's project, as numbered migrations:

```sql
-- migration: 1
CREATE TABLE item (id INTEGER PRIMARY KEY, title TEXT NOT NULL, done INTEGER NOT NULL DEFAULT 0);

-- migration: 2
CREATE INDEX item_done ON item(done);
```

The host applies new migrations when the app is saved; a saved migration is
never edited, so a change is always the next migration.

- `db.query(sql, params)` resolves with the rows of one `SELECT`, each keyed
  by column name. A query matching more than `MAXIMUM_QUERY_ROWS` (1,000)
  rows fails; add `LIMIT`.
- `db.exec(sql, params)` runs one or more statements in one transaction and
  resolves with `{ changes }`. `params` binds the `?` placeholders of a single
  statement.
- After any write, by the app, its Agent or a routine, the host sends
  `db.changed`; `useQuery` and `watchQuery` run their query again.
- `routine.run(name)` starts one of the app's own routines now and resolves
  with its run, like `runAgent`. Routines made for other apps are refused
  with `not_allowed`.

An app can also report a result to its Agent, which reads it in the chat and
answers:

```ts
import { postInteraction } from "@openseal/app";
await postInteraction({ score: 8, of: 10, topic: "times tables" }, { summary: "Scored 8 out of 10" });
```

`values` is a plain JSON object of at most 4 KB and `summary` one line of at
most 200 characters. Only an app in its own chat can report; elsewhere the
request fails with `not_allowed`.

## Right-click menu

Inside HelloSeal a right-click shows HelloSeal's own menu. The frame keeps
the host from seeing clicks, so the app asks for it with `openMenu` from its
`onContextMenu`; the host draws the app's items first, then its own: "Ask
<Agent> about this" (when `about` names what was clicked), Copy (when text is
selected) and Reload app. It resolves with the id of the app item picked, or
`null`.

```tsx
import { openMenu } from "@openseal/app";

<li onContextMenu={event => openMenu(event, [{ id: "applied", label: "Mark as applied" }], { about: job.title }).then(id => id === "applied" && markApplied(job))}>
```

- An item is `{ id, label, danger?, disabled? }`: ids of 1 to 64 letters,
  digits or `. _ : -`, unique; labels one line of at most 60 characters; at
  most `MAXIMUM_MENU_ITEMS` (12). Invalid items reject with
  `invalid_request` and the browser's menu shows.
- `about` is a few words naming the thing (at most 300 characters); the
  selected text is sent for Copy (at most 4,000).
- Outside HelloSeal, in a downloaded app, or with Shift held, the browser's
  own menu shows and `openMenu` resolves `null`.
- With `@openseal/app/ui` every place that does not open its own menu gets
  HelloSeal's, and `data-about="…"` on an element names it (see UI.md).

## Components

`@openseal/app/ui` has components in HelloSeal's look (Page, Board, Sheet,
Table, Chart, Markdown and more) and its colours as CSS variables. Inside
OpenSeal's canvas they follow the look of the space the app is shown in
(the host's `theme.changed` event). See [UI.md](UI.md).

## Where it runs

- **In OpenSeal's canvas** nothing needs configuring. The app runs in a
  sandboxed frame and talks to the page through versioned messages
  (`src/protocol.ts`); the host checks every request against the app's
  permissions. A request from the app appears in the chat as the user's turn.
- **Downloaded and self-hosted**, call `configure({ baseUrl, appId, appKey })`
  once. The app key can only start this app's Agent and routines and use
  this app's database, is subject to its limits, and can be revoked in
  OpenSeal at any time. Without pushed events, watched queries re-run every
  few seconds.

## Errors

Every failure is an `OpenSealAppError` with a `code`: `not_available`,
`not_allowed`, `limit_reached`, `not_found`, `invalid_request` (including
SQL the database refused, with its message) or `unavailable`.

## Develop

```sh
npm run typecheck
npm test   # node --test, Node 22.18 or later
```
