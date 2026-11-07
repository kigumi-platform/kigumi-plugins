// The Workflows tab of a catalog entity (catalog-entity-ui.v1): the workflows
// that target it, each a link to its form for this entity. Plain markup in
// its own light DOM, drawn with the kit, so the page can draw it (kit mode).

import { sections } from "./groups.js";

const TAB = "workflows-tab";

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

function card(w, k) {
  const a = el("a", null, { class: "k-card", href: w.href });
  a.addEventListener("click", (e) => {
    e.preventDefault();
    k.navigate(w.href);
  });
  a.append(el("h3", w.title));
  if (w.description) a.append(el("p", w.description, { class: "k-muted" }));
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
      this.replaceChildren(el("p", `No workflows (${err.message}).`, { class: "k-muted" }));
    });
  }

  async #render() {
    const k = this.kigumi;
    const q = new URLSearchParams({ entity: k.entityRef });
    const r = await k.fetch(`/workflows?${q}`, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
    if (!body.items.length) {
      this.replaceChildren(el("p", "No workflows for this entity.", { class: "k-muted" }));
      return;
    }
    this.replaceChildren(...sections(body.items, body.categories).map((s) => {
      const section = el("section");
      if (s.title) section.append(el("h2", s.title));
      const grid = el("div", null, { class: "k-grid" });
      grid.append(...s.items.map((w) => card(w, k)));
      section.append(grid);
      return section;
    }));
  }
}

if (!customElements.get(TAB)) customElements.define(TAB, Tab);
