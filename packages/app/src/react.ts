/**
 * React helpers for apps. Most apps need only these two:
 *
 *   const { start, state, running } = useRun();
 *   const { rows } = useQuery<{ status: string; count: number }>("SELECT status, count(*) AS count FROM item GROUP BY status");
 */
import { useCallback, useEffect, useRef, useState } from "react";
import { type Row, type Run, type RunRequest, type RunState, type SqlValue, runAgent, watchQuery } from "./index.ts";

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
