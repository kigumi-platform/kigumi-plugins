// The Dagu runs of a catalog entity (catalog-entity-ui.v1): the Workflow runs
// card on the Overview, with the latest few, and the Workflows tab, with
// every run page by page. Both ask this plugin's API through the kigumi
// context and are plain markup in their own light DOM, drawn with the kit,
// so the page can draw them (kit mode).

const CARD = "catalog-dagu-runs";
const TAB = "catalog-dagu-workflows";

const TONES = {
  running: "k-tone-info",
  succeeded: "k-tone-ok",
  failed: "k-tone-danger",
  partially_succeeded: "k-tone-warning",
  aborted: "k-tone-warning",
  rejected: "k-tone-warning",
};

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

function date(s) {
  const d = s ? new Date(s) : null;
  return d && !Number.isNaN(d.getTime()) ? d : null;
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

function ago(d) {
  const secs = Math.round((d.getTime() - Date.now()) / 1000);
  for (const [unit, size] of [["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (Math.abs(secs) >= size) return relative.format(Math.round(secs / size), unit);
  }
  return relative.format(secs, "second");
}

function duration(start, end) {
  if (!start) return "";
  const secs = Math.max(0, Math.round(((end ?? new Date()).getTime() - start.getTime()) / 1000));
  if (secs < 60) return `${secs}s`;
  if (secs < 3600) return `${Math.floor(secs / 60)}m ${secs % 60}s`;
  return `${Math.floor(secs / 3600)}h ${Math.floor((secs % 3600) / 60)}m`;
}

function row(r) {
  const start = date(r.startedAt);
  const end = date(r.finishedAt);
  const link = el("a", r.dag, { href: r.url, target: "_blank", rel: "noopener" });
  const status = el("span", r.status.replaceAll("_", " "), { class: `k-badge ${TONES[r.status] ?? ""}`.trim() });
  const started = start ? el("time", ago(start), { datetime: start.toISOString(), title: start.toLocaleString() }) : "";
  const tr = el("tr");
  for (const cell of [link, status, started, duration(start, end)]) {
    const td = el("td");
    td.append(cell);
    tr.append(td);
  }
  return tr;
}

function table(runs) {
  const head = el("tr");
  for (const h of ["Workflow", "Status", "Started", "Duration"]) head.append(el("th", h));
  const thead = el("thead");
  thead.append(head);
  const tbody = el("tbody");
  tbody.append(...runs.map(row));
  const t = el("table");
  t.append(thead, tbody);
  return [t, tbody];
}

class Runs extends HTMLElement {
  #started = false;

  // limit is how many runs a page holds; more says whether to page.
  get limit() {
    return 5;
  }
  get more() {
    return false;
  }

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.#render().catch((err) => {
      console.error(`${this.localName}:`, err);
      this.replaceChildren(el("p", `No workflow runs (${err.message}).`, { class: "k-muted" }));
    });
  }

  async #page(cursor) {
    const k = this.kigumi;
    const q = new URLSearchParams({ ref: k.entityRef, limit: String(this.limit) });
    if (cursor) q.set("cursor", cursor);
    const r = await k.fetch(`/runs?${q}`, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
    return body;
  }

  async #render() {
    const first = await this.#page();
    if (!first.selector) {
      this.replaceChildren(el("p", "This entity has none of the fields its Dagu labels are made of.", { class: "k-muted" }));
      return;
    }
    const labels = el("p", null, { class: "k-muted" });
    labels.append("Runs labelled ", el("code", first.selector.replaceAll(",", ", ")));
    if (!first.runs.length) {
      this.replaceChildren(labels, el("p", "No runs yet.", { class: "k-muted" }));
      return;
    }
    const [t, tbody] = table(first.runs);
    const parts = [t];
    if (this.more) {
      parts.unshift(labels);
      if (first.next) parts.push(this.#loadMore(tbody, first.next));
    } else {
      const all = el("p");
      const link = el("a", "All runs", { href: "#" });
      link.addEventListener("click", (e) => {
        e.preventDefault();
        const k = this.kigumi;
        k.navigate(k.entityPath(k.entityRef, `${k.plugin}/workflows`));
      });
      all.append(link);
      parts.push(all);
    }
    this.replaceChildren(...parts);
  }

  #loadMore(tbody, next) {
    const p = el("p");
    const button = el("button", "Load more", { type: "button", class: "secondary" });
    button.addEventListener("click", async () => {
      button.disabled = true;
      try {
        const page = await this.#page(next);
        tbody.append(...page.runs.map(row));
        next = page.next;
        if (!next) p.remove();
      } catch (err) {
        this.kigumi.notify?.(`Cannot load more runs: ${err.message}`, { tone: "danger" });
      } finally {
        button.disabled = false;
      }
    });
    p.append(button);
    return p;
  }
}

class Workflows extends Runs {
  get limit() {
    return 25;
  }
  get more() {
    return true;
  }
}

if (!customElements.get(CARD)) customElements.define(CARD, Runs);
if (!customElements.get(TAB)) customElements.define(TAB, Workflows);
