/**
 * @openseal/app/ui: components that give an app HelloSeal's look and
 * behaviour. Inside OpenSeal the page already has them and their styles;
 * a self-hosted app also imports "@openseal/app/ui/styles.css". See UI.md.
 *
 *   import { Page, Header, Board, Sheet } from "@openseal/app/ui";
 *
 * Inside a host's frame the kit follows the host's look (theme.ts) and
 * shows the host's right-click menu where the app shows none (context-menu.ts).
 */
import { followContextMenus } from "./context-menu.ts";
import { followHostTheme } from "./theme.ts";

followHostTheme();
followContextMenus();

export type { Anchored } from "./anchor.ts";
export { Badge, Button, Card, Chip, Empty, Header, Page, Section, Stat } from "./basics.tsx";
export type { BadgeProps, ButtonProps, CardProps, ChipProps, EmptyProps, HeaderProps, PageProps, SectionProps, StatProps, Tone } from "./basics.tsx";
export { Board } from "./Board.tsx";
export type { BoardCardContent, BoardProps } from "./Board.tsx";
export type { BoardColumn, Item, StringKeys } from "./board-columns.ts";
export { Chart } from "./Chart.tsx";
export type { ChartProps, ChartSeries } from "./Chart.tsx";
export type { LabelKeys, NumberKeys } from "./chart-scale.ts";
export { LiveBrowser } from "./LiveBrowser.tsx";
export type { LiveBrowserProps } from "./LiveBrowser.tsx";
export { Markdown, Note } from "./Markdown.tsx";
export type { MarkdownProps, NoteProps } from "./Markdown.tsx";
export { Sheet } from "./Sheet.tsx";
export type { SheetProps } from "./Sheet.tsx";
export { Table } from "./Table.tsx";
export type { TableColumn, TableProps } from "./Table.tsx";
export { Tabs } from "./Tabs.tsx";
export type { Tab, TabsProps } from "./Tabs.tsx";
export { Timeline } from "./Timeline.tsx";
export type { TimelineEntry, TimelineProps } from "./Timeline.tsx";
