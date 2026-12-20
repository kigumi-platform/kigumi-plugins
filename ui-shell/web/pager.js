// The kit's pager, for a list too long for one page:
//
//   Showing 51–75 of 307   Rows [25]   ‹ 1 2 [3] 4 5 … 13 ›
//
// It draws plain markup with kit classes (.k-pager), so it works on a plugin
// page and in an entity page's sandboxed extension alike:
//
//   import { pager, Cursors } from "/_kigumi/ui/pager.js";
//
// An API that can skip to any page (an offset, or a page number) gives the
// page count; one that only answers a cursor to the next page is open-ended:
// the pager offers the pages seen so far, then "…" and ›, and Cursors keeps
// where each of them starts.

// SIZES are the rows a page may hold, as the pager offers them.
export const SIZES = [25, 50, 100, 200];

// rangeText says which rows are shown: "Showing 101–200 of 1,234", "of
// 10,000+" when the total is capped (at least that many), and no "of" when
// it is not known. start is the first row's place, from 0.
export function rangeText({ start = 0, count = 0, total, capped = false }) {
  const n = (v) => v.toLocaleString("en-US");
  if (count <= 0) return typeof total === "number" && total > 0 ? `None here, of ${n(total)}${capped ? "+" : ""}` : "None";
  const range = `Showing ${n(start + 1)}–${n(start + count)}`;
  if (typeof total !== "number") return range;
  return `${range} of ${n(total)}${capped ? "+" : ""}`;
}

// pageItems are the page buttons to draw for page (from 1) of pages: every
// page when there are 7 or fewer, else the first, the last and those around
// page, with "gap" where some are left out; with more, pages beyond the
// last are not known yet, so a gap follows it.
export function pageItems(page, pages, more = false) {
  const out = [];
  if (pages <= 7) {
    for (let i = 1; i <= pages; i++) out.push(i);
  } else {
    let from = Math.max(2, page - 1);
    let to = Math.min(pages - 1, page + 1);
    if (page <= 4) [from, to] = [2, 5];
    if (page >= pages - 3) [from, to] = [pages - 4, pages - 1];
    out.push(1);
    if (from > 2) out.push("gap");
    for (let i = from; i <= to; i++) out.push(i);
    if (to < pages - 1) out.push("gap");
    out.push(pages);
  }
  if (more) out.push("gap");
  return out;
}

// Cursors keeps where each page seen of a cursor API starts: its cursor and
// the place of its first row. Pages are numbered from 1. After an answer,
// shown() says which page it was, how many rows it had and the cursor of
// the next ("" or absent at the end). For the pager: pages is how many may
// be asked for (those seen, and the next), more that the last of them may
// have more after it.
//
// With a key, it keeps them in the browser's history entry too
// (history.state), so a reload, or Back to the page, shows the same page:
// a cursor cannot be skipped to, and the page's address would not hold
// them. Make the key of the list and its filters, such as "runs?" +
// query, so other filters start at page 1.
export class Cursors {
  #pages = [{ cursor: "", start: 0 }];
  #end = false; // the last page is known to be the last
  #key = "";
  page = 1;

  constructor(key = "") {
    this.#key = key ? `kigumi.pager:${key}` : "";
    const kept = this.#key ? globalThis.history?.state?.[this.#key] : null;
    const ok = (p) => p && typeof p.cursor === "string" && Number.isInteger(p.start) && p.start >= 0;
    if (Array.isArray(kept?.pages) && kept.pages.length && kept.pages.every(ok) && kept.pages[0].cursor === "" &&
      Number.isInteger(kept.page) && kept.page >= 1 && kept.page <= kept.pages.length) {
      this.#pages = kept.pages.map((p) => ({ cursor: p.cursor, start: p.start }));
      this.#end = kept.end === true;
      this.page = kept.page;
    }
  }

  // keep puts the pages seen in the history entry, under the key.
  #keep() {
    const h = globalThis.history;
    if (!this.#key || !h?.replaceState) return;
    const state = { ...(h.state ?? {}), [this.#key]: { pages: this.#pages, end: this.#end, page: this.page } };
    try {
      h.replaceState(state, "");
    } catch {
      // A state the browser will not keep, such as one too big: pages
      // are still kept here, only not across a reload.
    }
  }

  reset() {
    this.#pages = [{ cursor: "", start: 0 }];
    this.#end = false;
    this.page = 1;
    this.#keep();
  }

  // cursor is page p's cursor, "" for the first.
  cursor(p = this.page) {
    return this.#pages[p - 1]?.cursor ?? "";
  }

  // start is the place of page p's first row.
  start(p = this.page) {
    return this.#pages[p - 1]?.start ?? 0;
  }

  // shown records page p's answer: count rows, next the cursor of the page
  // after. Pages past p are kept while the answer agrees with them.
  shown(p, count, next) {
    this.page = p;
    if (!(next && this.#pages[p]?.cursor === next)) {
      this.#pages.length = p;
      this.#end = !next;
      if (next) this.#pages.push({ cursor: next, start: this.start(p) + count });
    }
    this.#keep();
  }

  get pages() {
    return this.#pages.length;
  }

  get more() {
    return !this.#end;
  }
}

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

// pager draws a pager for page (from 1) of pages. With more, pages past
// pages are not known yet (an open-ended list, or a capped total), and the
// next one can still be asked for when hasNext. on.page(p) is called to go
// to page p; with on.size the rows per page can be chosen from sizes, size
// being the current one. label names the list for assistive technology,
// such as "Pages of events".
export function pager({ page, pages, more = false, hasNext, start, count, total, capped, size, sizes = SIZES, label = "Pages", on = {} }) {
  const nav = el("nav", null, { class: "k-pager", "aria-label": label });
  nav.append(el("span", rangeText({ start, count, total, capped }), { class: "k-pager-range", "aria-live": "polite" }));
  if (on.size) {
    const pick = el("label", "Rows ");
    const select = el("select", null, { class: "k-small", "aria-label": "Rows per page" });
    const choices = sizes.includes(size) ? sizes : [...sizes, size].sort((a, b) => a - b);
    for (const v of choices) {
      const o = el("option", String(v), { value: String(v) });
      if (v === size) o.selected = true;
      select.append(o);
    }
    select.addEventListener("change", () => on.size(Number(select.value)));
    pick.append(select);
    nav.append(pick);
  }
  const next = hasNext ?? (page < pages || more);
  const go = (text, p, enabled, attrs) => {
    const b = el("button", text, { type: "button", class: "secondary k-small", ...attrs });
    b.disabled = !enabled || !on.page;
    if (on.page) b.addEventListener("click", () => on.page(p));
    return b;
  };
  const list = el("span", null, { class: "k-pager-pages" });
  list.append(go("‹", page - 1, page > 1, { "aria-label": "Previous page", title: "Previous page" }));
  for (const it of pageItems(page, Math.max(pages, 1), more)) {
    if (it === "gap") {
      list.append(el("span", "…", { class: "k-pager-gap", "aria-hidden": "true" }));
      continue;
    }
    const b = go(String(it), it, it !== page, { "aria-label": `Page ${it}` });
    if (it === page) {
      b.setAttribute("aria-current", "page");
      b.disabled = false;
      b.tabIndex = -1;
    }
    list.append(b);
  }
  list.append(go("›", page + 1, next, { "aria-label": "Next page", title: "Next page" }));
  nav.append(list);
  return nav;
}
