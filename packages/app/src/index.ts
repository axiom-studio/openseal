/**
 * @openseal/app: what an OpenSeal app imports to work with its Agent.
 *
 *   import { db, runAgent } from "@openseal/app";
 *   const open = await db.query("SELECT id, title FROM item WHERE done = ?", [0]);
 *   await db.exec("UPDATE item SET done = 1 WHERE id = ?", [open[0].id]);
 *   const run = await runAgent({ message: "Research NVDA", values: { ticker: "NVDA" } });
 *   const result = await run.done();
 *   await postInteraction({ score: 8, of: 10 }, { summary: "Scored 8 out of 10" });
 *
 * Inside the chat's canvas it talks to the host page. A downloaded app calls
 * configure() once with the OpenSeal address and its app key.
 */
import {
  type CallSessionPage, type ExecResult, type Interaction, type Json, MAXIMUM_CALLS_PAGE, MAXIMUM_RUN_LABEL_LENGTH, type Row, type RunRequest, type RunState, type SqlValue, TERMINAL_STATUSES, type Transcript, interactionRequestProblem,
} from "./protocol.ts";
import { type HostWindow, type HttpOptions, OpenSealAppError, type Transport, frameTransport, httpTransport } from "./transport.ts";

export type { AppErrorCode, CallSession, CallSessionPage, ExecResult, Interaction, Json, Row, RunRequest, RunState, RunStatus, SqlValue, ThemeChange, ThemeScheme, Transcript, TranscriptEntry } from "./protocol.ts";
export { MAXIMUM_CALLS_PAGE, MAXIMUM_INTERACTION_SUMMARY_LENGTH, MAXIMUM_INTERACTION_VALUES_BYTES, MAXIMUM_QUERY_ROWS, MAXIMUM_RUN_LABEL_LENGTH } from "./protocol.ts";
export { OpenSealAppError } from "./transport.ts";
export type { HttpOptions } from "./transport.ts";

/**
 * The size a Desk shows an app's widget at. An app may add src/Widget.tsx,
 * whose default export receives { size } and shows the app at a glance.
 */
export type WidgetSize = "small" | "medium" | "large";
export interface WidgetProps { size: WidgetSize }

let transport: Transport | undefined;
let pollMs = 2_000;

/** Use the OpenSeal API directly. Needed only outside OpenSeal. */
export function configure(options: HttpOptions): void {
  transport = httpTransport(options);
  pollMs = Math.max(500, options.pollMs ?? 2_000);
}

/** For tests and custom hosts. */
export function useTransport(next: Transport | undefined, options: { pollMs?: number } = {}): void {
  transport = next;
  pollMs = Math.max(0, options.pollMs ?? pollMs);
}

const embeddedWindow = (): HostWindow | undefined => {
  const win = (globalThis as { window?: Window }).window;
  return win && win.parent && win.parent !== win ? win as unknown as HostWindow : undefined;
};

function current(): Transport {
  if (!transport) {
    const win = embeddedWindow();
    if (win) transport = frameTransport(win);
  }
  if (!transport) throw new OpenSealAppError("not_available", "Not running inside OpenSeal. Call configure() with your OpenSeal address and app key.");
  return transport;
}

const isTerminal = (state: RunState) => TERMINAL_STATUSES.has(state.status);
/** A delay that ends early when `until` settles, so finished work leaves no timer behind. */
const sleep = (ms: number, until?: Promise<unknown>) => {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const delay = new Promise(resolve => { timer = setTimeout(resolve, ms); });
  return (until ? Promise.race([delay, until]) : delay).finally(() => clearTimeout(timer));
};

/** A run the app started. */
export interface Run {
  readonly runId: string;
  /** The latest known state. */
  readonly state: RunState;
  /** Called on every change until the run finishes. Returns an unsubscribe function. */
  onUpdate(listener: (state: RunState) => void): () => void;
  /** Resolves when the run completes, fails or is canceled. */
  done(): Promise<RunState>;
  cancel(): Promise<RunState>;
}

/**
 * Ask the Agent to do something. The request appears in the app's chat as
 * the user's turn and runs with the app's permissions.
 */
export async function runAgent(request: RunRequest): Promise<Run> {
  if (!request || typeof request.message !== "string" || !request.message.trim()) {
    throw new OpenSealAppError("invalid_request", "runAgent needs a message describing the request.");
  }
  const label = typeof request.label === "string" ? request.label.trim() : "";
  if (request.label !== undefined && (typeof request.label !== "string" || [...label].length > MAXIMUM_RUN_LABEL_LENGTH)) {
    throw new OpenSealAppError("invalid_request", `A run label is text of at most ${MAXIMUM_RUN_LABEL_LENGTH} characters.`);
  }
  const channel = current();
  return follow(channel, await channel.request("run.start", { message: request.message.trim(), ...(request.values ? { values: request.values } : {}), ...(label ? { label } : {}) }));
}

/** Follows a started run through pushed updates, polling as well for missed ones. */
function follow(channel: Transport, first: RunState): Run {
  let state = first;
  const listeners = new Set<(state: RunState) => void>();
  let settle: ((state: RunState) => void) | undefined;
  const finished = new Promise<RunState>(resolve => { settle = resolve; });
  const accept = (next: RunState) => {
    if (next.runId !== state.runId || isTerminal(state)) return;
    state = next;
    for (const listener of listeners) listener(state);
    if (isTerminal(state)) { settle?.(state); stopEvents(); }
  };
  const stopEvents = channel.subscribe("run.updated", accept);
  if (isTerminal(state)) { settle?.(state); stopEvents(); } else void (async () => {
    // Events arrive from the canvas host; polling covers exported apps and any missed event.
    while (!isTerminal(state)) {
      await sleep(pollMs, finished);
      if (isTerminal(state)) break;
      try { accept(await channel.request("run.get", { runId: state.runId })); } catch { /* keep the last known state and retry */ }
    }
  })();
  return {
    get runId() { return state.runId; },
    get state() { return state; },
    onUpdate(listener) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    done: () => finished,
    async cancel() { const next = await channel.request("run.cancel", { runId: state.runId }); accept(next); return state; },
  };
}

const sqlRequest = (sql: string, params: SqlValue[]) => {
  if (typeof sql !== "string" || !sql.trim()) throw new OpenSealAppError("invalid_request", "A database request needs SQL.");
  if (!Array.isArray(params) || params.some(value => value !== null && !["number", "string", "boolean"].includes(typeof value))) {
    throw new OpenSealAppError("invalid_request", "SQL params must be an array of strings, numbers, booleans or null.");
  }
  return { sql, ...(params.length ? { params } : {}) };
};

/**
 * The app's database: SQLite, one per person who uses the app, with the
 * tables in the app's schema.sql. The app's Agent and routines read and write
 * the same database. Bind values with ? placeholders and params.
 */
export const db = {
  /** Rows of one SELECT, keyed by column name. A query matching more than MAXIMUM_QUERY_ROWS rows fails; add LIMIT. */
  async query<T extends Row = Row>(sql: string, params: SqlValue[] = []): Promise<T[]> {
    const request = sqlRequest(sql, params);
    return (await current().request("db.query", request)).rows as T[];
  },
  /** Run one or more statements in one transaction: all apply or none. Watched queries re-run once it commits. */
  async exec(sql: string, params: SqlValue[] = []): Promise<ExecResult> {
    const request = sqlRequest(sql, params);
    return await current().request("db.exec", request);
  },
};

/**
 * Run a query now and again after every change to the database; the
 * listener gets each result. Returns an unsubscribe function.
 */
export function watchQuery<T extends Row = Row>(sql: string, params: SqlValue[], listener: (rows: T[]) => void, onError?: (error: Error) => void): () => void {
  const request = sqlRequest(sql, params);
  const channel = current();
  let active = true;
  let latest = 0;
  let stopped: () => void = () => undefined;
  const stopping = new Promise<void>(resolve => { stopped = resolve; });
  const refresh = async () => {
    const ticket = ++latest;
    try {
      const { rows } = await channel.request("db.query", request);
      // Only the newest query's answer counts, whatever order answers arrive in.
      if (active && ticket === latest) listener(rows as T[]);
    } catch (cause) {
      if (active && ticket === latest) onError?.(cause instanceof Error ? cause : new Error(String(cause)));
    }
  };
  const stop = channel.subscribe("db.changed", () => { void refresh(); });
  void refresh();
  if (!channel.live) void (async () => {
    while (active) {
      await sleep(Math.max(pollMs, 5_000), stopping);
      if (active) await refresh();
    }
  })();
  return () => { active = false; stopped(); stop(); };
}

/**
 * The app's routines. An app may start only routines made for it, by the
 * name they were given.
 */
export const routine = {
  /** Start a routine now. Resolves with its run, which updates like one from runAgent. */
  async run(name: string): Promise<Run> {
    if (typeof name !== "string" || !name.trim()) throw new OpenSealAppError("invalid_request", "routine.run needs the routine's name.");
    const channel = current();
    return follow(channel, await channel.request("routine.run", { name: name.trim() }));
  },
};

/**
 * Report a result to the Agent, such as a finished quiz's score. The Agent
 * reads it in the chat and answers. values is a plain JSON object of at
 * most 4 KB; summary is one line of at most 200 characters. Only an app in
 * its own chat can report. Resolves with the stored result.
 */
export async function postInteraction(values: Record<string, Json>, options: { summary?: string } = {}): Promise<Interaction> {
  const summary = typeof options.summary === "string" ? options.summary.trim() : options.summary;
  const request = { values, ...(summary !== undefined && summary !== "" ? { summary } : {}) };
  const problem = interactionRequestProblem(request);
  if (problem) throw new OpenSealAppError("invalid_request", problem);
  return await current().request("interaction.post", request);
}

/**
 * The calls the person viewing the app had with its Agent, and the meetings
 * the Agent joined for them, with what was said in each.
 */
export const calls = {
  /** One page of sessions, newest first; pass nextCursor for the next. */
  async list(options: { cursor?: string; limit?: number } = {}): Promise<CallSessionPage> {
    return await current().request("calls.list", pageRequest(options));
  },
  /** One page of a session's transcript, oldest first; pass nextAfterSequence for the next. */
  async transcript(callSessionId: string, options: { afterSequence?: number; limit?: number } = {}): Promise<Transcript> {
    if (!callSessionId.trim()) throw new OpenSealAppError("invalid_request", "Name the call session to read.");
    return await current().request("calls.transcript", { callSessionId: callSessionId.trim(), ...pageRequest(options) });
  },
};

function pageRequest<T extends { limit?: number }>(options: T): T {
  if (options.limit !== undefined && (!Number.isInteger(options.limit) || options.limit < 1 || options.limit > MAXIMUM_CALLS_PAGE)) {
    throw new OpenSealAppError("invalid_request", `limit must be between 1 and ${MAXIMUM_CALLS_PAGE}.`);
  }
  return options;
}
