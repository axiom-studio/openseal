/**
 * Anchors name the places in an app that people can comment on. Every kit
 * component renders one as `data-anchor`, so the host can find an element
 * again after the app re-renders or is rebuilt. An anchor stays the same as
 * long as the record or label it was made from stays the same.
 */

/** Every kit component accepts an anchor; one is derived when it is left out. */
export interface Anchored {
  /** A stable name for comments to attach to. Defaults to one made from the component's id or label. */
  anchor?: string;
}

const MAXIMUM_SLUG_LENGTH = 48;

/** Lowercase words joined by dashes, safe inside an attribute selector. */
export function slug(value: string | number): string {
  return String(value)
    .normalize("NFKD")
    .replace(/[̀-ͯ]/g, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, MAXIMUM_SLUG_LENGTH)
    .replace(/-+$/g, "");
}

/**
 * The anchor for a component: the given one, else `<kind>-<slug of id or
 * label>`, else `<kind>-<fallback>` where fallback is React's position id.
 */
export function anchorFor(kind: string, anchor: string | undefined, name: string | number | undefined, fallback: string): string {
  if (anchor) return anchor;
  const named = name === undefined ? "" : slug(name);
  if (named) return `${kind}-${named}`;
  return `${kind}-${slug(fallback) || "0"}`;
}

/** The anchor of an item inside a component, such as a card in a board. */
export function childAnchor(parent: string, kind: string, id: string | number): string {
  return `${parent}/${kind}-${slug(id) || "0"}`;
}
