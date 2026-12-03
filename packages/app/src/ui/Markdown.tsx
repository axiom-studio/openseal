/** Markdown for text an Agent writes, and Note, a quiet block that holds it. */
import { type ReactNode, useMemo } from "react";
import type { Anchored } from "./anchor.ts";
import { useAnchor } from "./basics.tsx";
import { type Block, type Inline, parseMarkdown } from "./markdown.ts";

function inline(nodes: Inline[]): ReactNode[] {
  return nodes.map((node, index) => {
    switch (node.type) {
      case "text": return node.text;
      case "code": return <code key={index}>{node.text}</code>;
      case "strong": return <strong key={index}>{inline(node.children)}</strong>;
      case "em": return <em key={index}>{inline(node.children)}</em>;
      case "link": return <a key={index} href={node.href} target="_blank" rel="noopener noreferrer">{inline(node.children)}</a>;
    }
  });
}

function block(node: Block, index: number): ReactNode {
  switch (node.type) {
    case "paragraph": return <p key={index}>{inline(node.children)}</p>;
    case "heading": return node.level === 1 ? <h3 key={index}>{inline(node.children)}</h3> : <h4 key={index}>{inline(node.children)}</h4>;
    case "code": return <pre key={index}><code>{node.text}</code></pre>;
    case "list": {
      const items = node.items.map((item, at) => <li key={at}>{inline(item)}</li>);
      return node.ordered ? <ol key={index} start={node.start === 1 ? undefined : node.start}>{items}</ol> : <ul key={index}>{items}</ul>;
    }
  }
}

export interface MarkdownProps extends Anchored {
  /** Text with Markdown: paragraphs, # headings, - and 1. lists, **bold**, *italic*, `code`, [links](https://…). HTML stays text. */
  children: string;
}

/** Text the Agent wrote (an answer, a summary, a note), shown as formatted text. Links open in a new tab. */
export function Markdown({ children, anchor }: MarkdownProps) {
  const name = useAnchor("markdown", anchor);
  const blocks = useMemo(() => parseMarkdown(typeof children === "string" ? children : ""), [children]);
  return <div className="sui-markdown" data-anchor={name}>{blocks.map(block)}</div>;
}

export interface NoteProps extends Anchored {
  /** A short label above the text, such as "Answer" or "Why". */
  title?: string;
  /** Text renders as Markdown; elements render as they are. */
  children: ReactNode;
}

/** A quiet block of text on the card surface, such as the Agent's answer. */
export function Note({ title, children, anchor }: NoteProps) {
  const name = useAnchor("note", anchor, title);
  return (
    <div className="sui-note" data-anchor={name}>
      {title !== undefined && <div className="sui-note-title">{title}</div>}
      {typeof children === "string" ? <Markdown anchor={`${name}/text`}>{children}</Markdown> : children}
    </div>
  );
}
