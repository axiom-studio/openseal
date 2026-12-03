/** Board: columns of cards for items that move through stages. */
import { type DragEvent, type ReactNode, useState } from "react";
import { type Anchored, childAnchor } from "./anchor.ts";
import { CardBody, type CardProps, classes, pressable, useAnchor } from "./basics.tsx";
import { type BoardColumn, type Item, type StringKeys, groupItems, isMove } from "./board-columns.ts";

/** What a Board card shows; the Board makes the card itself. */
export type BoardCardContent = Pick<CardProps, "title" | "subtitle" | "meta" | "children">;

export interface BoardProps<T extends Item, C extends string = string> extends Anchored {
  columns: readonly BoardColumn<C>[];
  items: readonly T[];
  /** The item field holding its column id. */
  groupBy: StringKeys<T>;
  /** What each card shows. */
  card: (item: T) => BoardCardContent;
  /** Called when a card is clicked or opened with Enter; usually opens a Sheet. */
  onOpen?: (item: T) => void;
  /** Lets people drag cards between columns. Called once per drop into another column. */
  onMove?: (item: T, toColumn: C) => void;
  /** Shown in a column with no cards. */
  emptyColumn?: ReactNode;
}

const DRAG_TYPE = "application/x-seal-board-item";

/** Columns of cards. Clicking a card calls onOpen; with onMove, cards can be dragged to another column. */
export function Board<T extends Item, C extends string = string>({ columns, items, groupBy, card, onOpen, onMove, emptyColumn, anchor }: BoardProps<T, C>) {
  const name = useAnchor("board", anchor, columns.map(column => column.id).join(" "));
  const [dragging, setDragging] = useState<T | null>(null);
  const [over, setOver] = useState<C | null>(null);
  const { byColumn, unplaced } = groupItems(columns, items, groupBy);

  const drop = (column: C) => (event: DragEvent) => {
    event.preventDefault();
    setOver(null);
    const item = dragging;
    setDragging(null);
    if (item && onMove && isMove(item, groupBy, column)) onMove(item, column);
  };

  return (
    <div className="sui-board" data-anchor={name}>
      {columns.map(column => {
        const cards = byColumn.get(column.id) ?? [];
        const columnAnchor = childAnchor(name, "column", column.id);
        return (
          <section
            key={column.id}
            className="sui-board-column"
            data-anchor={columnAnchor}
            data-over={over === column.id ? "" : undefined}
            aria-label={column.title}
            onDragOver={onMove && dragging ? event => { event.preventDefault(); setOver(column.id); } : undefined}
            onDragLeave={onMove ? event => { if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setOver(null); } : undefined}
            onDrop={onMove ? drop(column.id) : undefined}
          >
            <header className="sui-board-head">
              <span className="sui-board-title">{column.title}</span>
              <span className="sui-board-count">{cards.length}</span>
            </header>
            {column.hint !== undefined && <p className="sui-board-hint">{column.hint}</p>}
            <div className="sui-board-cards">
              {cards.map(item => (
                <BoardCard key={item.id} item={item} anchor={childAnchor(columnAnchor, "card", item.id)} content={card(item)} onOpen={onOpen} draggable={Boolean(onMove)}
                  dragging={dragging?.id === item.id} onDragStart={() => setDragging(item)} onDragEnd={() => { setDragging(null); setOver(null); }} />
              ))}
              {cards.length === 0 && <div className="sui-board-empty">{emptyColumn ?? "Nothing here"}</div>}
            </div>
          </section>
        );
      })}
      {unplaced.length > 0 && (
        <section className="sui-board-column" data-anchor={childAnchor(name, "column", "unplaced")} aria-label="Not in a column">
          <header className="sui-board-head"><span className="sui-board-title">Not in a column</span><span className="sui-board-count">{unplaced.length}</span></header>
          <div className="sui-board-cards">
            {unplaced.map(item => <BoardCard key={item.id} item={item} anchor={childAnchor(name, "card", item.id)} content={card(item)} onOpen={onOpen} draggable={Boolean(onMove)}
              dragging={dragging?.id === item.id} onDragStart={() => setDragging(item)} onDragEnd={() => { setDragging(null); setOver(null); }} />)}
          </div>
        </section>
      )}
    </div>
  );
}

interface BoardCardProps<T extends Item> {
  item: T;
  anchor: string;
  content: BoardCardContent;
  onOpen?: (item: T) => void;
  draggable: boolean;
  dragging: boolean;
  onDragStart: () => void;
  onDragEnd: () => void;
}

function BoardCard<T extends Item>({ item, anchor, content, onOpen, draggable, dragging, onDragStart, onDragEnd }: BoardCardProps<T>) {
  const press = onOpen ? pressable(() => onOpen(item)) : {};
  return (
    <div
      className={classes("sui-card", "sui-board-card")}
      data-anchor={anchor}
      data-interactive={onOpen ? "" : undefined}
      data-dragging={dragging ? "" : undefined}
      draggable={draggable || undefined}
      onDragStart={draggable ? event => { event.dataTransfer.effectAllowed = "move"; event.dataTransfer.setData(DRAG_TYPE, String(item.id)); onDragStart(); } : undefined}
      onDragEnd={draggable ? onDragEnd : undefined}
      {...press}
    >
      <CardBody {...content} />
    </div>
  );
}
