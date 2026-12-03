/** Timeline: what happened, newest or oldest first, as you pass it. */
import type { ReactNode } from "react";
import { type Anchored, childAnchor } from "./anchor.ts";
import { type Tone, pressable, useAnchor } from "./basics.tsx";

export interface TimelineEntry {
  id: string | number;
  title: ReactNode;
  /** When it happened. A Date is shown in the reader's locale. */
  time: string | Date;
  body?: ReactNode;
  /** Colours the entry's dot. */
  tone?: Tone;
}

export interface TimelineProps<E extends TimelineEntry> extends Anchored {
  entries: readonly E[];
  /** Called when an entry is clicked or opened with Enter. */
  onOpen?: (entry: E) => void;
}

/** Entries on a line with their time. */
export function Timeline<E extends TimelineEntry>({ entries, onOpen, anchor }: TimelineProps<E>) {
  const name = useAnchor("timeline", anchor);
  return (
    <ol className="sui-timeline" data-anchor={name}>
      {entries.map(entry => (
        <li key={entry.id} className="sui-timeline-entry" data-tone={entry.tone ?? "primary"} data-anchor={childAnchor(name, "entry", entry.id)}
          data-interactive={onOpen ? "" : undefined} {...(onOpen ? pressable(() => onOpen(entry)) : {})}>
          <time className="sui-timeline-time" dateTime={entry.time instanceof Date ? entry.time.toISOString() : undefined}>
            {entry.time instanceof Date ? entry.time.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }) : entry.time}
          </time>
          <div className="sui-timeline-title">{entry.title}</div>
          {entry.body !== undefined && <div className="sui-timeline-body">{entry.body}</div>}
        </li>
      ))}
    </ol>
  );
}
