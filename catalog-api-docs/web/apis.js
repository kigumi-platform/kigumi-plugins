// The APIs tab of components, systems and the other entities the operator
// gives it (catalog-entity-ui.v1): the catalog creates
// <catalog-api-docs-apis>, gives it its kigumi context and the element asks
// this plugin's API for the APIs the entity provides, consumes or holds, then
// shows the chosen one's definition: OpenAPI with Scalar (scalar.js), any
// other kind as text. In a frame (where it runs unless the operator trusts it
// as native) it cannot reach the page at all.

import { addStyles, keymap, render, setTheme } from "./scalar.js";

const TAG = "catalog-api-docs-apis";

const RELATIONS = {
  providesApi: "Provided",
  consumesApi: "Consumed",
  hasPart: "In this system",
};

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

async function getJSON(k, path) {
  const r = await k.fetch(path, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw Object.assign(new Error(body?.error?.message ?? `HTTP ${r.status}`), { code: body?.error?.code });
  return body;
}

class APIs extends HTMLElement {
  #started = false;
  #seq = 0;
  #app = null; // Scalar's app for the API shown
  #head = el("div", null, { class: "k-toolbar" });
  #body = el("div");

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.addEventListener("kigumi:theme", (e) => setTheme(e.detail.theme));
    keymap(this.kigumi);
    this.#start().catch((err) => {
      console.error(`${TAG}:`, err);
      this.#note(this, `The APIs could not be listed (${err.message}).`);
    });
  }

  #note(where, text) {
    where.replaceChildren(el("p", text, { class: "k-muted" }));
  }

  async #start() {
    const k = this.kigumi;
    addStyles(k.basePath);
    // Scalar's sticky parts keep clear of the shell's bar (native), which a
    // frame does not have above it.
    this.style.setProperty("--scalar-custom-header-height", k.isolation === "frame" ? "0px" : "var(--k-shell-bar, 0px)");
    this.#note(this, "Loading…");
    const { items } = await getJSON(k, `/apis?ref=${encodeURIComponent(k.entityRef)}`);
    if (!items.length) {
      this.#note(this, "This entity provides and consumes no APIs you can read.");
      return;
    }
    this.replaceChildren(this.#head, this.#body);
    this.#show(items, items[0]);
  }

  // show draws the toolbar for api, one of items, and its definition.
  #show(items, api) {
    const k = this.kigumi;
    const n = ++this.#seq;
    const parts = [];
    if (items.length > 1) {
      const select = el("select", null, { "aria-label": "API" });
      for (const a of items) {
        const o = el("option", a.title, { value: a.ref });
        o.selected = a === api;
        select.append(o);
      }
      select.addEventListener("change", () => this.#show(items, items.find((a) => a.ref === select.value)));
      parts.push(select);
    } else {
      parts.push(el("strong", api.title));
    }
    for (const rel of api.relations) parts.push(el("span", RELATIONS[rel] ?? rel, { class: "k-badge" }));
    const open = el("a", "Open the API", { href: "#" });
    open.addEventListener("click", (e) => {
      e.preventDefault();
      k.navigate(k.entityPath(api.ref));
    });
    parts.push(open);
    this.#head.replaceChildren(...parts);

    this.#app?.destroy?.();
    this.#app = null;
    this.#note(this.#body, "Loading…");
    getJSON(k, `/definition?ref=${encodeURIComponent(api.ref)}`).then(
      async ({ type, definition }) => {
        if (n !== this.#seq) return;
        const mount = el("div");
        this.#body.replaceChildren(mount);
        if (type !== "openapi") {
          const pre = el("pre");
          pre.append(el("code", definition));
          mount.append(pre);
          return;
        }
        const app = await render(mount, definition, k);
        if (n === this.#seq) this.#app = app;
        else app?.destroy?.();
      },
      (err) => {
        if (n !== this.#seq) return;
        this.#note(this.#body, err.code === "no_definition" ? "This API has no definition (spec.definition)." : `The definition could not be shown (${err.message}).`);
      },
    );
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, APIs);
