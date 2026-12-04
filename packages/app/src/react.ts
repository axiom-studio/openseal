/**
 * React helpers for apps. Most apps need only these two:
 *
 *   const { start, state, running } = useRun();
 *   const { rows } = useQuery<{ status: string; count: number }>("SELECT status, count(*) AS count FROM item GROUP BY status");
 */
import { useCallback, useEffect, useRef, useState } from "react";
import {
  type CallSession, type Row, type Run, type RunRequest, type RunState, type SqlValue, type TranscriptEntry, calls, runAgent, watchQuery,
} from "./index.ts";

export function useRun() {
  const [state, setState] = useState<RunState | null>(null);
  const [error, setError] = useState<Error | null>(null);
  const run = useRef<Run | null>(null);
  const stop = useRef<(() => void) | null>(null);
  useEffect(() => () => { stop.current?.(); }, []);
  const start = useCallback(async (request: RunRequest) => {
    stop.current?.();
    setError(null);
    try {
      const next = await runAgent(request);
      run.current = next;
      setState(next.state);
      stop.current = next.onUpdate(setState);
      return next;
    } catch (cause) {
      setError(cause instanceof Error ? cause : new Error(String(cause)));
      return null;
    }
  }, []);
  const cancel = useCallback(async () => { if (run.current) setState(await run.current.cancel()); }, []);
  const running = Boolean(state && !["completed", "failed", "canceled"].includes(state.status));
  return { start, cancel, state, running, error };
}

/**
 * Rows of a query on the app's database, kept current: it re-runs whenever
 * the app, its Agent or a routine writes to the database.
 */
export function useQuery<T extends Row = Row>(sql: string, params: SqlValue[] = []) {
  const [rows, setRows] = useState<T[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<Error | null>(null);
  const key = JSON.stringify(params);
  useEffect(() => {
    setLoading(true);
    try {
      return watchQuery<T>(sql, JSON.parse(key) as SqlValue[],
        next => { setRows(next); setError(null); setLoading(false); },
        cause => { setError(cause); setLoading(false); });
    } catch (cause) {
      setError(cause instanceof Error ? cause : new Error(String(cause)));
      setLoading(false);
      return undefined;
    }
  }, [sql, key]);
  return { rows, loading, error };
}

/** Pages of a listing that grows with loadMore. */
function usePages<T>(load: (next?: string) => Promise<{ items: T[]; next?: string }>, key: string) {
  const [items, setItems] = useState<T[]>([]);
  const [next, setNext] = useState<string | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<Error | null>(null);
  const fetchPage = useCallback(async (after?: string, append = false) => {
    setLoading(true);
    try {
      const page = await load(after);
      setItems(current => append ? [...current, ...page.items] : page.items);
      setNext(page.next);
      setError(null);
    } catch (cause) {
      setError(cause instanceof Error ? cause : new Error(String(cause)));
    } finally {
      setLoading(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);
  useEffect(() => { void fetchPage(); }, [fetchPage]);
  const loadMore = useCallback(() => next === undefined ? Promise.resolve() : fetchPage(next, true), [fetchPage, next]);
  return { items, loading, error, hasMore: next !== undefined, loadMore };
}

/** The viewer's calls and meetings with the app's Agent, newest first. */
export function useCallSessions() {
  const { items, ...rest } = usePages<CallSession>(async cursor => {
    const page = await calls.list(cursor ? { cursor } : {});
    return { items: page.sessions, next: page.nextCursor };
  }, "calls");
  return { sessions: items, ...rest };
}

/** What was said in one call session, oldest first. */
export function useTranscript(callSessionId: string) {
  const { items, ...rest } = usePages<TranscriptEntry>(async after => {
    const page = await calls.transcript(callSessionId, after ? { afterSequence: Number(after) } : {});
    return { items: page.entries, next: page.nextAfterSequence === undefined ? undefined : String(page.nextAfterSequence) };
  }, callSessionId);
  return { entries: items, ...rest };
}
