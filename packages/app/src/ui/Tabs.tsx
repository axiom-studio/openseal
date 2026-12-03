/** Tabs: switch between views of the same place. */
import { type KeyboardEvent, type ReactNode, useRef, useState } from "react";
import { type Anchored, childAnchor } from "./anchor.ts";
import { useAnchor } from "./basics.tsx";

export interface Tab<Id extends string = string> {
  id: Id;
  label: string;
  /** A number after the label, such as how many records the view holds. */
  count?: number;
  /** What the tab shows. Leave out to render the view yourself from `value`. */
  content?: ReactNode;
}

export interface TabsProps<Id extends string> extends Anchored {
  tabs: readonly Tab<Id>[];
  /** The selected tab when you control it; pair with onChange. */
  value?: Id;
  /** The first selected tab when the Tabs keep their own state. Defaults to the first tab. */
  defaultValue?: Id;
  onChange?: (id: Id) => void;
}

/** A row of pill tabs with their panel. Arrow keys move between tabs. */
export function Tabs<Id extends string>({ tabs, value, defaultValue, onChange, anchor }: TabsProps<Id>) {
  const name = useAnchor("tabs", anchor, tabs.map(tab => tab.id).join(" "));
  const [own, setOwn] = useState<Id | undefined>(defaultValue ?? tabs[0]?.id);
  const selected = value ?? own;
  const list = useRef<HTMLDivElement>(null);
  const select = (id: Id) => {
    setOwn(id);
    onChange?.(id);
  };
  const onKeyDown = (event: KeyboardEvent) => {
    const index = tabs.findIndex(tab => tab.id === selected);
    const step = event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0;
    const target = event.key === "Home" ? 0 : event.key === "End" ? tabs.length - 1 : step ? (index + step + tabs.length) % tabs.length : -1;
    if (target < 0 || !tabs[target]) return;
    event.preventDefault();
    select(tabs[target].id);
    list.current?.querySelectorAll<HTMLElement>("[role=tab]")[target]?.focus();
  };
  const current = tabs.find(tab => tab.id === selected);
  return (
    <div className="sui-tabs" data-anchor={name}>
      <div ref={list} className="sui-tab-list" role="tablist" onKeyDown={onKeyDown}>
        {tabs.map(tab => (
          <button key={tab.id} type="button" role="tab" id={`${name}-${tab.id}`} className="sui-tab" data-anchor={childAnchor(name, "tab", tab.id)}
            aria-selected={tab.id === selected} aria-controls={`${name}-panel`} tabIndex={tab.id === selected ? 0 : -1} onClick={() => select(tab.id)}>
            {tab.label}
            {tab.count !== undefined && <span className="sui-tab-count">{tab.count}</span>}
          </button>
        ))}
      </div>
      {current?.content !== undefined && (
        <div className="sui-tab-panel" role="tabpanel" id={`${name}-panel`} aria-labelledby={`${name}-${current.id}`}>{current.content}</div>
      )}
    </div>
  );
}
