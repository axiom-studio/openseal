/**
 * The contract between an app and the OpenSeal host. Inside the chat's
 * canvas the app runs in a sandboxed frame and these messages travel over
 * postMessage to the parent page; an exported app sends the same requests to
 * the OpenSeal API over HTTPS. The version lets either side refuse a message
 * it does not understand rather than guess.
 */
export const PROTOCOL_VERSION = 2;

export type Json = null | boolean | number | string | Json[] | { [key: string]: Json };

/** What the app asks the Agent to do. Values are the app's typed inputs. */
export interface RunRequest {
  /** A short, plain sentence describing the request, shown in the chat. */
  message: string;
  /** Typed inputs, such as form values. */
  values?: Record<string, Json>;
  /**
   * What the person pressed, in a few words ("Rebuild now", "Add 3 items"),
   * at most MAXIMUM_RUN_LABEL_LENGTH characters. The chat shows the request
   * as a small row with this label; without one it shortens the message.
   */
  label?: string;
}

/** At most 60 characters in a run request's label. */
export const MAXIMUM_RUN_LABEL_LENGTH = 60;

export type RunStatus = "queued" | "running" | "waiting" | "completed" | "failed" | "canceled";

export interface RunState {
  runId: string;
  status: RunStatus;
  /** The Agent's latest plain-language progress note, when there is one. */
  progress?: string;
  /** The final answer, once completed. */
  summary?: string;
  /** Structured output the Agent chose to return, once completed. */
  output?: Json;
  /** Why the run failed or was stopped, in plain words. */
  failure?: string;
}

/**
 * A value bound to a ? placeholder or read from a column. The app's database
 * is SQLite: booleans are stored as 1 and 0.
 */
export type SqlValue = null | number | string | boolean;
/** One row of a query, keyed by column name. */
export type Row = Record<string, SqlValue>;

/** The most rows one db.query returns; a query that matches more fails, so add LIMIT. */
export const MAXIMUM_QUERY_ROWS = 1000;

export interface SqlRequest {
  sql: string;
  /** Values for the ? placeholders, in order. */
  params?: SqlValue[];
}

export interface QueryResult { rows: Row[] }
export interface ExecResult {
  /** Rows inserted, updated or deleted. */
  changes: number;
}

/** Sent after any write to this app's database, by the app, its Agent or a routine. */
export type DbChange = Record<string, never>;

/** At most 4 KB of JSON in a reported result's values. */
export const MAXIMUM_INTERACTION_VALUES_BYTES = 4 * 1024;
/** At most 200 characters in a reported result's summary. */
export const MAXIMUM_INTERACTION_SUMMARY_LENGTH = 200;

/** A result the app reports to its Agent, such as a finished quiz's score. */
export interface InteractionRequest {
  /** A plain JSON object of at most 4 KB, e.g. { score: 8, of: 10, topic: "times tables" }. */
  values: Record<string, Json>;
  /** One line of plain text of at most 200 characters, e.g. "Scored 8 out of 10". */
  summary?: string;
}

/** A reported result as the chat stored it. */
export interface Interaction {
  id: string;
  values: Record<string, Json>;
  summary?: string;
  /** When it was stored (ISO 8601). */
  createdAt: string;
}

/** At most this many call sessions or transcript entries in one page. */
export const MAXIMUM_CALLS_PAGE = 50;

/**
 * A call with the app's Agent or a meeting it joined, as the person viewing
 * the app had it. kind, title and platform say which.
 */
export interface CallSession {
  id: string;
  conversationId: string;
  kind: "call" | "meeting";
  /** The meeting's name as its host showed it, e.g. "Courses". */
  title?: string;
  /** Where it took place, e.g. "Google Meet". */
  platform?: string;
  status: "active" | "ended";
  /** ISO 8601. */
  startedAt: string;
  endedAt?: string;
  summary?: { turns: number; replies: number; durationSeconds: number; outcome?: string };
}

export interface CallListRequest {
  /** nextCursor of the previous page. */
  cursor?: string;
  limit?: number;
}

export interface CallSessionPage {
  sessions: CallSession[];
  nextCursor?: string;
}

export interface TranscriptRequest {
  callSessionId: string;
  /** nextAfterSequence of the previous page. */
  afterSequence?: number;
  limit?: number;
}

/** One thing said in a call: a person's turn or the Agent's reply. */
export interface TranscriptEntry {
  messageId: string;
  sequence: number;
  role: "person" | "agent";
  /** Who spoke, as shown; empty when unknown ("Unknown speaker"). */
  speakerLabel?: string;
  text: string;
  /** ISO 8601. */
  at: string;
  /** A turn still being said. */
  provisional?: boolean;
  /** Set on a reply cut off by the listener: only this many characters were said. */
  heardCharacters?: number;
}

export interface Transcript {
  session: CallSession;
  entries: TranscriptEntry[];
  nextAfterSequence?: number;
}

/** At most 12 of the app's own items in one menu. */
export const MAXIMUM_MENU_ITEMS = 12;
/** At most 60 characters in a menu item's label. */
export const MAXIMUM_MENU_LABEL_LENGTH = 60;
/** At most 300 characters describing what was right-clicked. */
export const MAXIMUM_MENU_ABOUT_LENGTH = 300;
/** At most 4,000 characters of selected text offered for Copy. */
export const MAXIMUM_MENU_SELECTION_LENGTH = 4000;

/** One action the app offers on what was right-clicked. id: 1–64 chars of [A-Za-z0-9._:-]; label: 1–60 chars, one line. */
export interface MenuItem {
  id: string;
  label: string;
  /** Drawn as a destructive action, such as Delete. */
  danger?: boolean;
  /** Shown but not choosable. */
  disabled?: boolean;
}

/**
 * A right-click inside the app's frame. The host cannot see clicks in the
 * frame, so the app asks it to draw HelloSeal's menu there: the app's items
 * first, then the host's own ("Ask <Agent> about this", "Copy", "Reload app").
 */
export interface MenuRequest {
  /** Pointer position in CSS pixels relative to the frame's viewport (clientX/clientY). */
  x: number;
  y: number;
  /** The app's own actions, in order; may be empty (ids unique). */
  items: MenuItem[];
  /** What was right-clicked, in a few words (e.g. "Senior Backend Engineer · Monzo"); the host offers to ask the Agent about it. ≤300 chars. */
  about?: string;
  /** Text the person selected in the app; the host offers Copy. ≤4000 chars. */
  selection?: string;
}

/** The app item picked, or null when the menu closed or the host handled the choice. */
export interface MenuChoice { id: string | null }

export interface Methods {
  "run.start": { params: RunRequest; result: RunState };
  "run.get": { params: { runId: string }; result: RunState };
  "run.cancel": { params: { runId: string }; result: RunState };
  "db.query": { params: SqlRequest; result: QueryResult };
  "db.exec": { params: SqlRequest; result: ExecResult };
  /** Start one of this app's routines by name; only routines made for this app. */
  "routine.run": { params: { name: string }; result: RunState };
  "interaction.post": { params: InteractionRequest; result: Interaction };
  /** The viewer's calls and meetings with this app's Agent, newest first. */
  "calls.list": { params: CallListRequest; result: CallSessionPage };
  /** What was said in one of them, oldest first. */
  "calls.transcript": { params: TranscriptRequest; result: Transcript };
  /** Draw HelloSeal's right-click menu; answers once the person picks or closes it. */
  "menu.open": { params: MenuRequest; result: MenuChoice };
}
export type Method = keyof Methods;

/** The colour scheme a theme is drawn in. */
export type ThemeScheme = "light" | "dark";

/**
 * The look of the place the app is shown in: the space's own colours, type
 * and shapes, light or dark. The host sends it when the frame loads and
 * whenever the look or light/dark changes; the component kit applies it to
 * the page, so kit components and an app's CSS using `var(--seal-*)` follow.
 */
export interface ThemeChange {
  scheme: ThemeScheme;
  /** Resolved values of the kit's tokens, by CSS custom property name, e.g. { "--seal-primary": "#111418" }. Only `--seal-*` names apply. */
  tokens: Record<string, string>;
  fonts: {
    /** font-family stacks for body text, headings and code. */
    body?: string;
    display?: string;
    mono?: string;
    /** A https://fonts.googleapis.com/ stylesheet that loads those faces. */
    stylesheet?: string;
  };
}

/**
 * Whether the Agent's live browser is running in this chat. Sent when an app
 * first places a browser slot and whenever a browser session starts or ends.
 */
export interface BrowserState {
  active: boolean;
  /** The Agent's name, for words such as "The browser opens here when Rover starts it". */
  agent: string;
}

export interface Events {
  "run.updated": RunState;
  "db.changed": DbChange;
  "theme.changed": ThemeChange;
  "browser.changed": BrowserState;
}
export type EventName = keyof Events;

/** A box in the app's page, in CSS pixels relative to the app frame's viewport. */
export interface SlotRect {
  x: number;
  y: number;
  width: number;
  height: number;
}

/**
 * Where the app wants the Agent's live browser drawn. The host draws its own
 * viewer over that box, outside the app's frame: the app never receives the
 * stream. Sent when the box mounts, moves or resizes, and with rect null when
 * it leaves the page.
 */
export interface BrowserSlot {
  /** Names the box within the app; one app may place several, the host shows the browser in one. */
  id: string;
  rect: SlotRect | null;
  /**
   * The part of the box that shows, in the same coordinates: the box cut by
   * every ancestor that clips or scrolls its content and by the viewport.
   * The host draws only this part. Absent means the whole rect.
   */
  clip?: SlotRect;
  /** Whether any of the box is on screen. */
  visible: boolean;
}

/** One-way messages from the app to the host; the host never answers them. */
export interface Notices {
  "browser.slot": BrowserSlot;
}
export type NoticeName = keyof Notices;

export interface NoticeMessage<N extends NoticeName = NoticeName> {
  kind: "openseal-app-notice";
  version: typeof PROTOCOL_VERSION;
  notice: N;
  data: Notices[N];
}

export interface RequestMessage<M extends Method = Method> {
  kind: "openseal-app-request";
  version: typeof PROTOCOL_VERSION;
  id: string;
  method: M;
  params: Methods[M]["params"];
}

export interface ResponseMessage<M extends Method = Method> {
  kind: "openseal-app-response";
  version: typeof PROTOCOL_VERSION;
  id: string;
  ok: boolean;
  result?: Methods[M]["result"];
  error?: AppErrorShape;
}

export interface EventMessage<E extends EventName = EventName> {
  kind: "openseal-app-event";
  version: typeof PROTOCOL_VERSION;
  event: E;
  data: Events[E];
}

/** Reasons a request can fail, so apps can react without parsing prose. */
export type AppErrorCode =
  | "not_available" // no OpenSeal host or API reachable
  | "not_allowed" // this app may not do that (e.g. runs are off when published, or a routine of another app)
  | "limit_reached" // a rate or credit limit stopped the request
  | "not_found"
  | "invalid_request" // including SQL the database refused, with its message
  | "unavailable"; // a temporary failure; retrying later may succeed

export interface AppErrorShape {
  code: AppErrorCode;
  message: string;
}

const object = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null && !Array.isArray(value);

export function isResponseMessage(value: unknown): value is ResponseMessage {
  return object(value) && value.kind === "openseal-app-response" && value.version === PROTOCOL_VERSION &&
    typeof value.id === "string" && typeof value.ok === "boolean";
}

export function isEventMessage(value: unknown): value is EventMessage {
  return object(value) && value.kind === "openseal-app-event" && value.version === PROTOCOL_VERSION &&
    (value.event === "run.updated" || value.event === "db.changed" || value.event === "theme.changed" || value.event === "browser.changed") && object(value.data);
}

export function isNoticeMessage(value: unknown): value is NoticeMessage {
  return object(value) && value.kind === "openseal-app-notice" && value.version === PROTOCOL_VERSION &&
    value.notice === "browser.slot" && object(value.data);
}

export function isRequestMessage(value: unknown): value is RequestMessage {
  return object(value) && value.kind === "openseal-app-request" && value.version === PROTOCOL_VERSION &&
    typeof value.id === "string" && typeof value.method === "string" && object(value.params);
}

const plainObject = (value: unknown): value is Record<string, unknown> =>
  object(value) && (Object.getPrototypeOf(value) === Object.prototype || Object.getPrototypeOf(value) === null);

/**
 * Why a reported result would be refused, or undefined when it is valid:
 * values must be a plain JSON object of at most 4 KB and the summary, when
 * given, one line of at most 200 characters. Apps and hosts check the same.
 */
export function interactionRequestProblem(request: unknown): string | undefined {
  if (!plainObject(request)) return "A result needs values.";
  const { values, summary } = request;
  if (!plainObject(values)) return "Result values must be a plain object.";
  let encoded: string | undefined;
  try { encoded = JSON.stringify(values); } catch { return "Result values must be JSON."; }
  if (encoded === undefined || new TextEncoder().encode(encoded).length > MAXIMUM_INTERACTION_VALUES_BYTES) {
    return `Result values must be at most ${MAXIMUM_INTERACTION_VALUES_BYTES / 1024} KB of JSON.`;
  }
  if (summary !== undefined) {
    if (typeof summary !== "string" || [...summary.trim()].length > MAXIMUM_INTERACTION_SUMMARY_LENGTH) {
      return `A result summary must be text of at most ${MAXIMUM_INTERACTION_SUMMARY_LENGTH} characters.`;
    }
    if (/[\u0000-\u001f\u007f-\u009f]/.test(summary.trim())) return "A result summary must be one line of plain text.";
  }
  return undefined;
}

const MENU_ITEM_ID = /^[A-Za-z0-9._:-]{1,64}$/;
const CONTROL = /[\u0000-\u001f\u007f-\u009f]/;
const characters = (text: string) => [...text].length;

/**
 * Why a menu request would be refused, or undefined when it is valid: a
 * finite position, at most 12 items with unique ids and one-line labels of
 * at most 60 characters, and about and selection within their limits.
 * Apps and hosts check the same.
 */
export function menuRequestProblem(request: unknown): string | undefined {
  if (!plainObject(request)) return "A menu needs a position and items.";
  const { x, y, items, about, selection } = request;
  if (typeof x !== "number" || typeof y !== "number" || !Number.isFinite(x) || !Number.isFinite(y)) return "A menu needs the pointer's x and y.";
  if (!Array.isArray(items)) return "Menu items must be a list.";
  if (items.length > MAXIMUM_MENU_ITEMS) return `A menu has at most ${MAXIMUM_MENU_ITEMS} items.`;
  const ids = new Set<string>();
  for (const item of items) {
    if (!plainObject(item)) return "A menu item needs an id and a label.";
    const { id, label, danger, disabled } = item;
    if (typeof id !== "string" || !MENU_ITEM_ID.test(id)) return "A menu item id is 1 to 64 letters, digits or . _ : -.";
    if (ids.has(id)) return `Menu item ids must be unique; "${id}" repeats.`;
    ids.add(id);
    if (typeof label !== "string" || !label.trim() || characters(label) > MAXIMUM_MENU_LABEL_LENGTH || CONTROL.test(label)) {
      return `A menu item label is one line of at most ${MAXIMUM_MENU_LABEL_LENGTH} characters.`;
    }
    if ((danger !== undefined && typeof danger !== "boolean") || (disabled !== undefined && typeof disabled !== "boolean")) {
      return "A menu item's danger and disabled are true or false.";
    }
  }
  if (about !== undefined && (typeof about !== "string" || characters(about) > MAXIMUM_MENU_ABOUT_LENGTH)) {
    return `A menu's about is text of at most ${MAXIMUM_MENU_ABOUT_LENGTH} characters.`;
  }
  if (selection !== undefined && (typeof selection !== "string" || characters(selection) > MAXIMUM_MENU_SELECTION_LENGTH)) {
    return `A menu's selection is text of at most ${MAXIMUM_MENU_SELECTION_LENGTH} characters.`;
  }
  return undefined;
}

export const TERMINAL_STATUSES: ReadonlySet<RunStatus> = new Set(["completed", "failed", "canceled"]);
