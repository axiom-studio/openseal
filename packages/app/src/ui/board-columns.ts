/** Placing a Board's items into its columns, kept apart from rendering so it can be tested headlessly. */

/** An item a Board or Table shows. `id` keeps its anchor and its React key stable. */
export interface Item { id: string | number }

/** A column of a Board. */
export interface BoardColumn<Id extends string = string> {
  id: Id;
  title: string;
  /** Shown under the title, such as a short hint of what belongs here. */
  hint?: string;
}

/** The keys of T whose values are strings: what a Board can group by. */
export type StringKeys<T> = { [K in keyof T]-?: T[K] extends string ? K : never }[keyof T] & string;

/**
 * Groups items by the column their `groupBy` field names, keeping their
 * order. Items naming no known column are returned apart, so a Board can show
 * them instead of silently dropping them.
 */
export function groupItems<T extends Item>(columns: readonly BoardColumn[], items: readonly T[], groupBy: StringKeys<T>): { byColumn: Map<string, T[]>; unplaced: T[] } {
  const byColumn = new Map<string, T[]>(columns.map(column => [column.id, []]));
  const unplaced: T[] = [];
  for (const item of items) {
    const list = byColumn.get(item[groupBy] as string);
    if (list) list.push(item);
    else unplaced.push(item);
  }
  return { byColumn, unplaced };
}

/** A drop is a move only when it lands in a different column. */
export function isMove<T extends Item>(item: T, groupBy: StringKeys<T>, toColumn: string): boolean {
  return item[groupBy] as string !== toColumn;
}
