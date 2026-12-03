/** Table: records in rows. */
import type { ReactNode } from "react";
import { type Anchored, childAnchor } from "./anchor.ts";
import { Empty, pressable, useAnchor } from "./basics.tsx";
import type { Item } from "./board-columns.ts";

export interface TableColumn<T> {
  /** The record field this column shows. */
  key: keyof T & string;
  label: string;
  /** Shows the cell yourself; by default the field's value as text. */
  render?: (row: T) => ReactNode;
  /** Numbers and amounts read best aligned to the end. */
  align?: "start" | "end";
  /** A CSS width such as "120px" or "30%". */
  width?: string;
}

export interface TableProps<T extends Item> extends Anchored {
  columns: readonly TableColumn<T>[];
  rows: readonly T[];
  /** Called when a row is clicked or opened with Enter; usually opens a Sheet. */
  onOpen?: (row: T) => void;
  /** Shown instead of the table when there are no rows. */
  empty?: ReactNode;
}

/** Rows of records. Clicking a row calls onOpen. Scrolls sideways on narrow screens. */
export function Table<T extends Item>({ columns, rows, onOpen, empty, anchor }: TableProps<T>) {
  const name = useAnchor("table", anchor, columns.map(column => column.key).join(" "));
  if (rows.length === 0) return <div data-anchor={name}>{empty ?? <Empty title="Nothing yet" />}</div>;
  return (
    <div className="sui-table-wrap" data-anchor={name}>
      <table className="sui-table">
        <thead>
          <tr>{columns.map(column => <th key={column.key} scope="col" data-align={column.align} style={column.width ? { width: column.width } : undefined}>{column.label}</th>)}</tr>
        </thead>
        <tbody>
          {rows.map(row => (
            <tr key={row.id} data-anchor={childAnchor(name, "row", row.id)} data-interactive={onOpen ? "" : undefined} {...(onOpen ? pressable(() => onOpen(row)) : {})}>
              {columns.map(column => <td key={column.key} data-align={column.align}>{column.render ? column.render(row) : cellText(row[column.key])}</td>)}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/** A plain field as text: dates in the reader's locale, nothing for empty values. */
export function cellText(value: unknown): string {
  if (value === null || value === undefined) return "";
  if (value instanceof Date) return value.toLocaleDateString();
  if (typeof value === "number") return value.toLocaleString();
  if (typeof value === "boolean") return value ? "Yes" : "No";
  if (typeof value === "object") return JSON.stringify(value);
  return String(value);
}
