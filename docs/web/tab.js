// The Docs tab of a catalog entity (catalog-entity-ui.v1): the docs that
// document it, browsed in the tab. With one doc its pages are shown in place,
// its navigation and what is on the page beside them, and its links between
// pages stay in the tab (#/<page>). With several the tab opens on a card for
// each (#/), a card opens its doc in the tab (#/<namespace>/<name>/<page>), and
// a switcher above the doc's navigation moves to another one or back to the
// cards. The tab is plain markup in its own light DOM, drawn with the kit, so
// the page can draw it (kit mode).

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

// docHash is where a doc's page is in the tab when the entity has several.
function docHash(d, path) {
  const h = `#/${encodeURIComponent(d.namespace)}/${encodeURIComponent(d.name)}`;
  return path ? `${h}/${encodeURI(path)}` : h;
}

// card opens a doc in the tab.
function card(d) {
  const a = el("a", null, { class: "k-card", href: docHash(d, "") });
  a.append(el("h3", d.title));
  if (d.description) a.append(el("p", d.description, { class: "k-muted" }));
  if (d.type) {
    const meta = el("p");
    meta.append(el("span", d.type, { class: "k-badge" }));
    a.append(meta);
  }
  return a;
}

// diagramCard stands for a Mermaid diagram, which the tab cannot draw (the
// page's kit copy keeps no script-drawn SVG): a card that opens the page in
// Docs. Diagrams drawn on the server are images, which it shows.
function diagramCard(href) {
  const a = el("a", null, { class: "k-card", href, "data-out": "" });
  a.append(el("strong", "Diagram"), el("p", "Open this page in Docs to see it.", { class: "k-muted" }));
  return a;
}

// themeImages shows the server-drawn diagrams in root in theme's colours.
function themeImages(root, theme) {
  for (const img of root.querySelectorAll("figure.doc-diagram > img")) {
    const [path] = img.getAttribute("src").split("?");
    img.setAttribute("src", theme === "dark" ? `${path}?theme=dark` : path);
  }
}

// switcher moves between the docs: one option a doc, grouped by type when
// there is more than one, and a link back to the cards.
function switcher(docs, current) {
  const titles = new Map();
  for (const d of docs) titles.set(d.title, (titles.get(d.title) ?? 0) + 1);
  const option = (d) => {
    const label = titles.get(d.title) > 1 ? `${d.title} (${d.namespace})` : d.title;
    const o = el("option", label, { value: String(docs.indexOf(d)) });
    if (d === current) o.setAttribute("selected", "");
    return o;
  };
  const groups = Map.groupBy(docs, (d) => d.type || "Other");
  const select = el("select", null, { "aria-label": "Doc", "data-docs": "" });
  if (groups.size > 1) {
    for (const [type, ds] of groups) {
      const g = el("optgroup", null, { label: type });
      g.append(...ds.map(option));
      select.append(g);
    }
  } else {
    select.append(...docs.map(option));
  }
  const box = el("p", null, { class: "k-form" });
  box.append(el("a", "\u2190 All docs", { href: "#/" }), select);
  return box;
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
  #docs = []; // the entity's docs
  #doc = null; // the doc shown; null, the cards
  #path = null; // the page shown
  #seq = 0; // the page asked for last

  connectedCallback() {
    if (!this.kigumi || this.#started) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.addEventListener("click", (e) => this.#click(e));
    this.addEventListener("kigumi:theme", () => themeImages(this, this.kigumi.theme));
    this.addEventListener("change", (e) => {
      const d = e.target.matches?.("select[data-docs]") && this.#docs[Number(e.target.value)];
      if (d) this.#go(docHash(d, ""), true);
    });
    addEventListener("hashchange", () => {
      const { doc, path } = this.#route(location.hash);
      if (this.#docs.length && (doc !== this.#doc || (doc && path !== this.#path))) this.#open(doc, path, "", false);
    });
    this.#render().catch((err) => this.#failed(err));
  }

  #failed(err) {
    console.error(`${TAB}:`, err);
    this.replaceChildren(el("p", `No docs (${err.message}).`, { class: "k-muted" }));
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
    this.#docs = items;
    const { doc, path } = this.#route(location.hash);
    await this.#open(doc, path, "", false);
  }

  // #route is the doc and page a fragment names; a doc that is not one of
  // the entity's, the cards.
  #route(hash) {
    if (this.#docs.length === 1) return { doc: this.#docs[0], path: pageOf(hash) ?? "" };
    if (!hash.startsWith("#/")) return { doc: null, path: "" };
    const [ns, name = "", ...rest] = hash.slice(2).split("/");
    try {
      const doc = this.#docs.find((d) => d.namespace === decodeURIComponent(ns) && d.name === decodeURIComponent(name));
      return doc ? { doc, path: decodeURIComponent(rest.join("/")) } : { doc: null, path: "" };
    } catch {
      return { doc: null, path: "" };
    }
  }

  // #hash is where a doc's page is in the tab.
  #hash(d, path) {
    if (this.#docs.length > 1) return docHash(d, path);
    return path ? `#/${encodeURI(path)}` : "";
  }

  #push(hash) {
    if (hash !== location.hash) history.pushState(history.state, "", hash || location.pathname + location.search);
  }

  // #go moves the tab to what a fragment names, as a new history entry when
  // push is set.
  #go(hash, push) {
    if (push) this.#push(hash);
    const { doc, path } = this.#route(hash);
    this.#open(doc, path, "", false).catch((err) => this.#failed(err));
  }

  // #open shows a doc's page; a page it does not have, its first page; a doc
  // it cannot show, the cards.
  async #open(doc, path, fragment, push) {
    if (doc && (await this.#show(doc, path, fragment, push))) return;
    if (doc && path && (await this.#show(doc, "", "", false))) return;
    if (this.#docs.length > 1) {
      this.#overview();
      return;
    }
    this.replaceChildren(el("p", "This doc has no pages.", { class: "k-muted" }));
  }

  #overview() {
    ++this.#seq;
    this.#doc = this.#path = null;
    const grid = el("div", null, { class: "k-grid" });
    grid.append(...this.#docs.map(card));
    this.replaceChildren(grid);
  }

  // #click keeps the doc's links and the tab's own in the tab; the page
  // follows the others.
  #click(e) {
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    const a = e.target.closest?.("a[href]");
    if (!a || !this.contains(a) || "out" in a.dataset) return;
    const href = a.getAttribute("href");
    if (href.startsWith("#/")) {
      e.preventDefault();
      this.#go(href, true);
      if (this.kigumi.viewport?.top > 0) this.scrollIntoView({ block: "start" });
      return;
    }
    if (href.startsWith("#")) {
      e.preventDefault();
      this.#scrollTo(href.slice(1));
      return;
    }
    const d = this.#doc;
    const base = d?.href;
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
    this.#show(d, p, i < 0 ? "" : rest.slice(i + 1), true).then((ok) => {
      // Not a page, such as a file it links to: the Docs page shows it.
      if (!ok) this.kigumi.navigate(href);
    });
  }

  // #show shows a page of a doc, or answers false when there is none.
  async #show(d, path, fragment, push) {
    const k = this.kigumi;
    const seq = ++this.#seq;
    let page;
    try {
      page = await getJSON(k, `/docs/${encodeURIComponent(d.namespace)}/${encodeURIComponent(d.name)}/page?${new URLSearchParams({ path })}`);
    } catch (err) {
      if (err.status === 404) return false;
      throw err;
    }
    if (seq !== this.#seq) return true;
    this.#doc = d;
    this.#path = page.path;
    if (push) this.#push(this.#hash(d, page.path));

    const main = el("div");
    const bar = el("p", null, { class: "k-muted" });
    bar.append(el("a", `Open in Docs`, { href: page.href, "data-out": "" }));
    if (page.editHref) {
      bar.append(
        " · ",
        el("a", "Edit page", {
          href: page.editHref,
          target: "_blank",
          rel: "noopener noreferrer",
          title: `Edit on ${new URL(page.editHref).host}`,
          "data-out": "",
        }),
      );
    }
    // The plugin renders and sanitises pages; the page draws a kit copy of
    // this markup, which keeps only plain elements.
    const body = document.createRange().createContextualFragment(page.html);
    for (const fig of body.querySelectorAll("figure.doc-diagram:not(:has(img))")) fig.replaceWith(diagramCard(page.href));
    themeImages(body, this.kigumi.theme);
    main.append(bar, body);
    let head;
    if (this.#docs.length > 1) {
      head = switcher(this.#docs, d);
    } else {
      head = el("p");
      head.append(el("strong", d.title));
    }
    const toc = page.toc ?? [];
    if (pages(page.nav) > 1 || toc.length || this.#docs.length > 1) {
      const side = el("nav", null, { class: "k-nav", "aria-label": `${d.title} pages` });
      side.append(head, navList(page.nav));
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
