// The API summary card on the Overview tab of catalog API entities
// (catalog-entity-ui.v1). It asks this plugin's API, through the kigumi
// context, for a summary of the entity's definition and links to the
// Definition tab.

const TAG = "catalog-api-docs-summary";

const STYLE = `
:host { display: block; font-size: .9rem; }
dl { display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: .35rem 1rem; margin: 0; }
dt { color: var(--k-muted); }
dd { margin: 0; overflow-wrap: anywhere; }
code { font-family: var(--k-mono); font-size: .85em; }
p { margin: 0; color: var(--k-muted); }
a { color: var(--k-primary); cursor: pointer; }
.more { margin-top: .8rem; }
`;

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

class Summary extends HTMLElement {
  #root = this.attachShadow({ mode: "open" });

  connectedCallback() {
    if (this.#root.childElementCount || !this.kigumi) return;
    this.#show(el("p", "Loading…"));
    this.#render().catch((err) => {
      console.error(`${TAG}:`, err);
      this.#show(el("p", `No summary (${err.message}).`));
    });
  }

  #show(...nodes) {
    this.#root.replaceChildren(el("style", STYLE), ...nodes);
  }

  async #render() {
    const k = this.kigumi;
    const r = await k.fetch(`/summary?ref=${encodeURIComponent(k.entityRef)}`, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);

    const dl = el("dl");
    const row = (term, ...value) => {
      const dd = el("dd");
      dd.append(...value);
      dl.append(el("dt", term), dd);
    };
    if (body.title) row("Title", body.title);
    if (body.version) row("Version", body.version);
    row("Format", body.openapi.startsWith("Swagger") ? body.openapi : `OpenAPI ${body.openapi}`);
    row("Operations", String(body.operations));
    if (body.servers?.length) row("Servers", ...body.servers.flatMap((s, i) => [i ? el("br") : "", el("code", s)]));

    const more = el("p", null, { class: "more" });
    const link = el("a", "View the definition", { href: "#" });
    link.addEventListener("click", (e) => {
      e.preventDefault();
      k.navigate(k.entityPath(k.entityRef, `${k.plugin}/definition`));
    });
    more.append(link);
    this.#show(dl, more);
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, Summary);
