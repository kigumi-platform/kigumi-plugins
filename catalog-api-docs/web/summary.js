// The API summary card on the Overview tab of catalog API entities
// (catalog-entity-ui.v1). It asks this plugin's API, through the kigumi
// context, for a summary of the entity's definition and links to the
// Definition tab. It is plain markup in its own light DOM, drawn with the
// kit, so the page can draw it (kit mode).

const TAG = "catalog-api-docs-summary";

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

class Summary extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.#render().catch((err) => {
      console.error(`${TAG}:`, err);
      this.replaceChildren(el("p", `No summary (${err.message}).`, { class: "k-muted" }));
    });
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

    const more = el("p");
    const link = el("a", "View the definition", { href: "#" });
    link.addEventListener("click", (e) => {
      e.preventDefault();
      k.navigate(k.entityPath(k.entityRef, `${k.plugin}/definition`));
    });
    more.append(link);
    this.replaceChildren(dl, more);
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, Summary);
