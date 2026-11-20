// The Workflows tab of a catalog entity (catalog-entity-ui.v1): the workflows
// that target it, each opening its form for this entity in a dialog. The tab
// is plain markup in its own light DOM, drawn with the kit, so the page can
// draw it (kit mode); the dialog's element runs in a frame of its own.

import { banner, el as node, runLink, startForm } from "./form.js";
import { sections } from "./groups.js";

const TAB = "workflows-tab";
const FORM = "workflows-form";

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
    if (!k.dialog?.open) {
      k.navigate(w.href);
      return;
    }
    k.dialog
      .open({ element: FORM, title: w.title, size: "large", data: { namespace: w.namespace, name: w.name, entity: k.entityRef, href: w.href } })
      .catch((err) => k.notify?.(`Cannot open the workflow: ${err.message}`, { tone: "danger" }));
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

// Form is a workflow's form in a dialog, which keeps the user on the entity.
class Form extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (!this.kigumi || this.#started) return;
    this.#started = true;
    const k = this.kigumi;
    const style = document.createElement("link");
    style.rel = "stylesheet";
    style.href = new URL("./workflows.css", import.meta.url).href;
    document.head.append(style);
    const show = (...nodes) => this.replaceChildren(...nodes.filter(Boolean));
    const { href, ...data } = k.dialog.data;
    startForm({
      ...data,
      // The dialog's frame has no <kigumi-picker>: an entity field is picked on the workflow's page.
      openPage: () => {
        k.dialog.close();
        k.navigate(href);
      },
      call: (path, init) => k.fetch(`/workflows${path}`, init),
      show,
      top: () => [],
      finish: (run) => [
        node("p", {}, runLink(run, run.external ? {} : {
          onclick: (e) => {
            e.preventDefault();
            k.navigate(run.href);
          },
        })),
        node("div", { className: "wf-nav" }, node("button", { type: "button", onclick: () => k.dialog.close() }, "Done")),
      ],
    }).catch((err) => show(banner(err.message, "danger")));
  }
}

if (!customElements.get(TAB)) customElements.define(TAB, Tab);
if (!customElements.get(FORM)) customElements.define(FORM, Form);
