// The Docs tab of a catalog entity (catalog-entity-ui.v1): the docs that
// document it. With one, its home page is shown in place; with several, a
// card for each. The tab is plain markup in its own light DOM, drawn with
// the kit, so the page can draw it (kit mode).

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
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

function card(d) {
  const a = el("a", null, { class: "k-card", href: d.href });
  a.append(el("h3", d.title));
  if (d.description) a.append(el("p", d.description, { class: "k-muted" }));
  return a;
}

class Tab extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (!this.kigumi || this.#started) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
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
    const d = items[0];
    const page = await getJSON(k, `/docs/${encodeURIComponent(d.namespace)}/${encodeURIComponent(d.name)}/page?path=`);
    const body = el("div");
    // The plugin renders and sanitises pages; the page draws a kit copy of
    // this markup, which keeps only plain elements.
    body.append(document.createRange().createContextualFragment(page.html));
    const bar = el("p", null, { class: "k-actions" });
    bar.append(el("a", `Open ${d.title} in Docs`, { href: d.href }));
    this.replaceChildren(bar, body);
  }
}

if (!customElements.get(TAB)) customElements.define(TAB, Tab);
