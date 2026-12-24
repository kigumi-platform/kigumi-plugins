// The Deliveries tab of an EventSubscription (catalog-entity-ui.v1): what
// became of its latest events, and its dead letters, which may be tried
// again. Through the plugin's own API as the signed-in user. Plain markup
// in its own light DOM, drawn with the kit (kit mode).

import { pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";

const PAGE = 25;

const RESULTS = {
  delivered: { label: "Delivered", tone: "k-tone-ok" },
  dead_lettered: { label: "Dead letter", tone: "k-tone-danger" },
  not_allowed: { label: "Not allowed", tone: "", title: "The subscription's service account can't read what this event is about, so it wasn't sent" },
  not_selected: { label: "Not selected", tone: "", title: "The subscription's entities don't include what this event is about, so it wasn't sent" },
  retried: { label: "Tried again", tone: "k-tone-info" },
};

const RESYNCS = {
  gap: "Resync: some events couldn't be sent",
  overflow: "Resync: the queue was full",
  bulk: "Resync: many entities changed at once",
  start: "Resync: the subscription started",
  resume: "Resync: the subscription was resumed",
};

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

function ago(d) {
  const secs = Math.round((d.getTime() - Date.now()) / 1000);
  for (const [unit, size] of [["year", 31536000], ["month", 2592000], ["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (Math.abs(secs) >= size) return relative.format(Math.round(secs / size), unit);
  }
  return relative.format(secs, "second");
}

function when(s) {
  const d = s ? new Date(s) : null;
  if (!d || Number.isNaN(d.getTime())) return el("span", "—", { class: "k-muted" });
  return el("time", ago(d), { datetime: d.toISOString(), title: format(d) });
}

function problem(status, body) {
  if (status === 403) return "You don't have permission to see this subscription's deliveries. Ask its owners for access.";
  if (status >= 500) return "Couldn't load deliveries: kigumi can't be reached right now. Try again.";
  return `Couldn't load deliveries: ${body?.error?.message ?? `HTTP ${status}`}. Try again.`;
}

// headers lists HTTP headers, sorted; masked ones show as "…".
function headers(h) {
  const dl = el("dl", null, { class: "k-small" });
  for (const k of Object.keys(h ?? {}).sort()) {
    dl.append(el("dt", k), el("dd", (h[k] ?? []).join(", ")));
  }
  return dl;
}

// pre shows a body, as indented JSON when it is JSON.
function pre(text) {
  if (!text) return el("p", "No body.", { class: "k-muted k-small" });
  let shown = text;
  try {
    shown = JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    // not JSON: as it came
  }
  const p = el("pre", null, { class: "k-small" });
  p.append(el("code", shown));
  return p;
}

class Deliveries extends HTMLElement {
  #started = false;
  page = 1;
  box = el("div");
  summary = el("span", null, { class: "k-muted k-small", role: "status" });

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    const bar = el("div", null, { class: "k-toolbar" });
    const button = el("button", "Refresh", { type: "button", class: "secondary" });
    button.addEventListener("click", () => this.load());
    bar.append(button, this.summary);
    this.replaceChildren(bar, this.box);
    this.load();
  }

  disconnectedCallback() {
    this.#started = false;
  }

  async load(p) {
    if (p) this.page = p;
    const params = new URLSearchParams({ entity: this.kigumi.entityRef, limit: String(PAGE) });
    if (this.page > 1) params.set("cursor", String((this.page - 1) * PAGE));
    if (!this.box.childElementCount) this.box.replaceChildren(el("p", "Loading…", { class: "k-muted", role: "status" }));
    let r, body;
    try {
      r = await this.kigumi.fetch(`/deliveries?${params}`, { headers: { Accept: "application/json" } });
      body = await r.json().catch(() => ({}));
    } catch (err) {
      this.box.replaceChildren(el("p", `Couldn't load deliveries: ${err.message}. Try again.`, { class: "k-error", role: "alert" }));
      return;
    }
    if (!r.ok) {
      this.box.replaceChildren(el("p", problem(r.status, body), { class: r.status === 403 ? "k-muted" : "k-error", role: "alert" }));
      return;
    }
    const items = body.items ?? [];
    const parts = [];
    this.summary.textContent = [
      body.queued ? `${body.queued} waiting` : "Nothing waiting",
      body.deadLetters ? `${body.deadLetters} dead ${body.deadLetters === 1 ? "letter" : "letters"}` : "",
    ].filter(Boolean).join(" · ");
    parts.push(items.length ? this.table(items) : el("p", "No events sent yet.", { class: "k-muted" }));
    const pages = Math.max(1, Math.ceil((body.total ?? 0) / PAGE));
    if (pages > 1) {
      parts.push(pager({
        page: this.page, pages, start: (this.page - 1) * PAGE, count: items.length, total: body.total, label: "Pages of deliveries",
        on: { page: async (n) => { await this.load(n); this.box.scrollIntoView({ block: "start" }); } },
      }));
    }
    this.box.replaceChildren(...parts);
  }

  table(items) {
    const table = el("table", null, { class: "k-middle" });
    const head = el("thead");
    const hr = el("tr");
    for (const h of ["Event", "Result", "Answer", "Tries", "When", ""]) hr.append(el("th", h, { scope: "col" }));
    head.append(hr);
    const tbody = el("tbody");
    for (const d of items) {
      const what = el("td");
      if (d.resync) {
        what.append(el("span", RESYNCS[d.resync] ?? "Resync"));
      } else {
        what.append(el("code", d.type ?? "—"));
        if (d.subject) what.append(el("div", d.subject, { class: "k-muted k-small" }));
      }
      const res = RESULTS[d.result] ?? { label: d.result, tone: "" };
      const result = el("td");
      result.append(el("span", res.label, { class: `k-badge ${res.tone}`.trim(), ...(res.title ? { title: res.title } : {}) }));
      const answer = el("td", [d.status ? `HTTP ${d.status}` : "", d.message && !d.message.startsWith("HTTP") ? d.message : ""].filter(Boolean).join(" · ") || "—", { class: "k-small" });
      const at = el("td");
      at.append(when(d.at));
      const action = el("td", null, { class: "k-actions" });
      const tr = el("tr");
      if (d.inspectable) {
        const b = el("button", "Details", { type: "button", class: "secondary k-small", "aria-expanded": "false" });
        b.addEventListener("click", () => this.inspect(d.id, b, tr));
        action.append(b, " ");
      }
      if (d.retryable) {
        const b = el("button", "Try again", { type: "button", class: "secondary k-small" });
        b.addEventListener("click", () => this.retry(d.id, b));
        action.append(b);
      }
      tr.append(what, result, answer, el("td", String(d.attempts)), at, action);
      tbody.append(tr);
    }
    table.append(head, tbody);
    return table;
  }

  // inspect shows, in a row under tr, what the delivery sent and got back.
  async inspect(id, button, tr) {
    if (tr.nextElementSibling?.dataset.detail === id) {
      tr.nextElementSibling.remove();
      button.setAttribute("aria-expanded", "false");
      button.textContent = "Details";
      return;
    }
    const row = el("tr", null, { "data-detail": id });
    const cell = el("td", null, { colspan: "6" });
    row.append(cell);
    tr.after(row);
    button.setAttribute("aria-expanded", "true");
    button.textContent = "Hide";
    cell.append(el("p", "Loading…", { class: "k-muted", role: "status" }));
    const params = new URLSearchParams({ entity: this.kigumi.entityRef });
    let r, body;
    try {
      r = await this.kigumi.fetch(`/deliveries/${encodeURIComponent(id)}?${params}`, { headers: { Accept: "application/json" } });
      body = await r.json().catch(() => ({}));
    } catch (err) {
      cell.replaceChildren(el("p", `Couldn't load the request: ${err.message}. Try again.`, { class: "k-error", role: "alert" }));
      return;
    }
    if (!r.ok) {
      const msg = r.status === 403
        ? "You don't have permission to see what this subscription sent. Ask its owners for access."
        : `Couldn't load the request: ${body?.error?.message ?? `HTTP ${r.status}`}.`;
      cell.replaceChildren(el("p", msg, { class: r.status === 403 ? "k-muted" : "k-error", role: "alert" }));
      return;
    }
    const x = body.exchange ?? {};
    const sent = el("section");
    sent.append(el("h3", "Request", { class: "k-subhead" }), el("p", null, { class: "k-small" }));
    sent.lastChild.append(el("code", `POST ${x.url ?? ""}`));
    sent.append(headers(x.requestHeaders), pre(x.requestBody));
    const got = el("section");
    got.append(el("h3", "Response", { class: "k-subhead" }));
    if (x.error) {
      got.append(el("p", `No answer: ${x.error}`, { class: "k-error k-small" }));
    } else {
      got.append(el("p", `HTTP ${x.status} · ${Math.round((x.seconds ?? 0) * 1000)} ms`, { class: "k-small" }), headers(x.responseHeaders), pre(x.responseBody));
    }
    const parts = [sent, got];
    if (x.truncated) parts.push(el("p", "Bodies longer than 16 KiB are cut.", { class: "k-muted k-small" }));
    cell.replaceChildren(...parts);
  }

  async retry(id, button) {
    button.disabled = true;
    const params = new URLSearchParams({ entity: this.kigumi.entityRef });
    try {
      const r = await this.kigumi.fetch(`/deliveries/${encodeURIComponent(id)}/retry?${params}`, { method: "POST" });
      if (!r.ok) {
        const body = await r.json().catch(() => ({}));
        throw new Error(r.status === 403 ? "you don't have permission to try deliveries again" : body?.error?.message ?? `HTTP ${r.status}`);
      }
    } catch (err) {
      button.disabled = false;
      button.replaceWith(el("span", `Couldn't try it again: ${err.message}.`, { class: "k-error k-small", role: "alert" }));
      return;
    }
    this.load();
  }
}

if (!customElements.get("notify-webhook-deliveries")) customElements.define("notify-webhook-deliveries", Deliveries);
