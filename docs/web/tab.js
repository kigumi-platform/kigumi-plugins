// The Docs tab of a catalog entity (catalog-entity-ui.v1): the docs that
// document it. With one, its pages are shown in place, its navigation and
// what is on the page beside them, and its links between pages stay in the
// tab (#/<page>); with several, a card for each. The tab is plain markup in
// its own light DOM, drawn with the kit, so the page can draw it (kit mode).

const TAB = "docs-tab";

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

async function getJSON(k, path) {
  const r = await k.fetch(path, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw Object.assign(new Error(body?.error?.message ?? `HTTP ${r.status}`), { status: r.status });
  return body;
}

function card(d) {
  const a = el("a", null, { class: "k-card", href: d.href });
  a.append(el("h3", d.title));
  if (d.description) a.append(el("p", d.description, { class: "k-muted" }));
  return a;
}

// navList is a doc's navigation as the kit's nested lists.
function navList(items) {
  const ul = el("ul");
  for (const it of items) {
    const li = el("li");
    if (it.href) {
      const a = el("a", it.title, { href: it.href });
      if (it.current) a.setAttribute("aria-current", "page");
      if (it.external) a.setAttribute("rel", "noopener noreferrer");
      li.append(a);
      if (it.children?.length) li.append(navList(it.children));
    } else {
      const section = el("details");
      section.open = !!it.open;
      section.append(el("summary", it.title), navList(it.children ?? []));
      li.append(section);
    }
    ul.append(li);
  }
  return ul;
}

// tocList is what is on a page: its level 2 headings, each with its level 3
// ones below it.
function tocList(toc) {
  const ul = el("ul");
  let sub = null;
  for (const h of toc) {
    const li = el("li");
    li.append(el("a", h.text, { href: `#${encodeURIComponent(h.id)}` }));
    if (h.level > 2 && ul.lastElementChild) {
      if (!sub) ul.lastElementChild.append((sub = el("ul")));
      sub.append(li);
    } else {
      ul.append(li);
      sub = null;
    }
  }
  return ul;
}

// pages counts the pages of a navigation.
function pages(items) {
  return items.reduce((n, it) => n + (it.href && !it.external ? 1 : 0) + pages(it.children ?? []), 0);
}

// pageOf is the page a fragment names: "#/runbooks/restart".
function pageOf(hash) {
  if (!hash.startsWith("#/")) return null;
  try {
    return decodeURIComponent(hash.slice(2));
  } catch {
    return null;
  }
}

class Tab extends HTMLElement {
  #started = false;
  #doc = null; // the entity's only doc
  #path = null; // the page shown
  #seq = 0; // the page asked for last

  connectedCallback() {
    if (!this.kigumi || this.#started) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.addEventListener("click", (e) => this.#click(e));
    addEventListener("hashchange", () => {
      const p = pageOf(location.hash) ?? "";
      if (this.#doc && p !== this.#path) this.#show(p, "", false);
    });
    this.#render().catch((err) => {
      console.error(`${TAB}:`, err);
      this.replaceChildren(el("p", `No docs (${err.message}).`, { class: "k-muted" }));
    });
  }

  async #render() {
    const k = this.kigumi;
    const { items } = await getJSON(k, `/docs?${new URLSearchParams({ entity: k.entityRef })}`);
    if (!items.length) {
      const help = el("p", null, { class: "k-muted" });
      help.append("No docs yet. Add a Documentation entity with this entity in ",
        el("code", "spec.documents"), " to show its pages here.");
      this.replaceChildren(el("h2", "No docs yet"), help);
      return;
    }
    if (items.length > 1) {
      const grid = el("div", null, { class: "k-grid" });
      grid.append(...items.map(card));
      this.replaceChildren(grid);
      return;
    }
    this.#doc = items[0];
    const at = pageOf(location.hash) ?? "";
    if (!(await this.#show(at, "", false)) && at) await this.#show("", "", false);
  }

  // #click keeps the doc's links in the tab; the page follows the others.
  #click(e) {
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    const a = e.target.closest?.("a[href]");
    if (!a || !this.contains(a) || "out" in a.dataset) return;
    const href = a.getAttribute("href");
    if (href.startsWith("#")) {
      e.preventDefault();
      this.#scrollTo(href.slice(1));
      return;
    }
    const base = this.#doc?.href;
    if (!base || !href.startsWith(base)) return;
    e.preventDefault();
    const rest = href.slice(base.length);
    const i = rest.indexOf("#");
    let p = i < 0 ? rest : rest.slice(0, i);
    try {
      p = decodeURIComponent(p);
    } catch {
      return;
    }
    this.#show(p, i < 0 ? "" : rest.slice(i + 1), true).then((ok) => {
      // Not a page, such as a file it links to: the Docs page shows it.
      if (!ok) this.kigumi.navigate(href);
    });
  }

  // #show shows a page of the doc, or answers false when there is none.
  async #show(path, fragment, push) {
    const k = this.kigumi;
    const d = this.#doc;
    const seq = ++this.#seq;
    let page;
    try {
      page = await getJSON(k, `/docs/${encodeURIComponent(d.namespace)}/${encodeURIComponent(d.name)}/page?${new URLSearchParams({ path })}`);
    } catch (err) {
      if (err.status === 404) return false;
      throw err;
    }
    if (seq !== this.#seq) return true;
    this.#path = page.path;
    const hash = page.path ? `#/${encodeURI(page.path)}` : "";
    if (push && hash !== location.hash) history.pushState(history.state, "", hash || location.pathname + location.search);

    const main = el("div");
    const bar = el("p", null, { class: "k-muted" });
    bar.append(el("a", `Open in Docs`, { href: page.href, "data-out": "" }));
    // The plugin renders and sanitises pages; the page draws a kit copy of
    // this markup, which keeps only plain elements.
    main.append(bar, document.createRange().createContextualFragment(page.html));
    const toc = page.toc ?? [];
    if (pages(page.nav) > 1 || toc.length) {
      const side = el("nav", null, { class: "k-nav", "aria-label": `${d.title} pages` });
      const title = el("p");
      title.append(el("strong", d.title));
      side.append(title, navList(page.nav));
      const split = el("div", null, { class: "k-split" });
      split.append(side, main);
      if (toc.length) {
        const on = el("nav", null, { class: "k-nav", "aria-label": "On this page" });
        on.append(el("p", "On this page", { class: "k-muted" }), tocList(toc));
        split.append(on);
      }
      this.replaceChildren(split);
    } else {
      this.replaceChildren(main);
    }
    if (fragment) this.#scrollTo(fragment);
    else if (push && k.viewport?.top > 0) this.scrollIntoView({ block: "start" });
    return true;
  }

  // #scrollTo brings a heading of the page into view: the page's copy has
  // no ids, so its fragment links cannot.
  #scrollTo(fragment) {
    let id = fragment;
    try {
      id = decodeURIComponent(fragment);
    } catch {
      // As written.
    }
    this.querySelector(`[id="${CSS.escape(id)}"]`)?.scrollIntoView({ block: "start" });
  }
}

if (!customElements.get(TAB)) customElements.define(TAB, Tab);
