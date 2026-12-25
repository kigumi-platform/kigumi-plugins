// The Received tab of an IncomingWebhook (catalog-entity-ui.v1): what came
// to it lately, and what became of each request. Through the plugin's own
// API as the signed-in user. Plain markup in its own light DOM, drawn with
// the kit (kit mode).

import { pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";

const PAGE = 25;

const RESULTS = {
  accepted: { label: "Event made", tone: "k-tone-ok" },
  duplicate: { label: "Sent before", tone: "", title: "A request with this event's id came before, so nothing new happened" },
  filtered: { label: "Filtered", tone: "", title: "No mapping takes this request, so no event was made" },
  refused: { label: "Refused", tone: "k-tone-warning", title: "The request didn't pass the incoming webhook's check" },
  unmatched: { label: "Unmatched", tone: "k-tone-danger", title: "The event is about no entity the service account can read" },
  forbidden: { label: "Forbidden", tone: "k-tone-danger", title: "The service account can't send events about this entity" },
  map_failed: { label: "Mapping failed", tone: "k-tone-danger" },
  invalid: { label: "Invalid", tone: "k-tone-danger" },
  too_old: { label: "Too old", tone: "k-tone-danger" },
  unsupported_type: { label: "Unsupported", tone: "k-tone-danger" },
};

const REFUSALS = {
  bad_signature: "Wrong signature",
  no_signature: "No signature",
  bad_token: "Wrong token",
  no_token: "No token",
  too_old: "Signed more than 5 minutes ago",
  bad_address: "From an address it doesn't allow",
  bad_body: "Too large, or cut off on the way",
  secret_unavailable: "The secret to check it with is missing or not usable",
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
  if (status === 403) return "You don't have permission to see what this incoming webhook received. Ask its owners for access.";
  if (status >= 500) return "Couldn't load requests: kigumi can't be reached right now. Try again.";
  return `Couldn't load requests: ${body?.error?.message ?? `HTTP ${status}`}. Try again.`;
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
    shown = JSON.stringify(typeof text === "string" ? JSON.parse(text) : text, null, 2);
  } catch {
    // not JSON: as it came
  }
  const p = el("pre", null, { class: "k-small" });
  p.append(el("code", shown));
  return p;
}

class Received extends HTMLElement {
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
      r = await this.kigumi.fetch(`/received?${params}`, { headers: { Accept: "application/json" } });
      body = await r.json().catch(() => ({}));
    } catch (err) {
      this.box.replaceChildren(el("p", `Couldn't load requests: ${err.message}. Try again.`, { class: "k-error", role: "alert" }));
      return;
    }
    if (!r.ok) {
      this.box.replaceChildren(el("p", problem(r.status, body), { class: r.status === 403 ? "k-muted" : "k-error", role: "alert" }));
      return;
    }
    const items = body.items ?? [];
    this.summary.textContent = body.refused ? `${body.refused} refused lately` : "";
    const parts = [items.length ? this.table(items) : el("p", "Nothing received yet. Point the tool's webhook at this incoming webhook's URL.", { class: "k-muted" })];
    const pages = Math.max(1, Math.ceil((body.total ?? 0) / PAGE));
    if (pages > 1) {
      parts.push(pager({
        page: this.page, pages, start: (this.page - 1) * PAGE, count: items.length, total: body.total, label: "Pages of requests",
        on: { page: async (n) => { await this.load(n); this.box.scrollIntoView({ block: "start" }); } },
      }));
    }
    this.box.replaceChildren(...parts);
  }

  table(items) {
    const table = el("table", null, { class: "k-middle" });
    const head = el("thead");
    const hr = el("tr");
    for (const h of ["Result", "Event", "Why", "From", "When", ""]) hr.append(el("th", h, { scope: "col" }));
    head.append(hr);
    const tbody = el("tbody");
    for (const d of items) {
      const res = RESULTS[d.result] ?? { label: d.result, tone: "" };
      const result = el("td");
      result.append(el("span", res.label, { class: `k-badge ${res.tone}`.trim(), ...(res.title ? { title: res.title } : {}) }));
      const what = el("td");
      if (d.type) {
        what.append(el("code", d.type));
        const sub = [d.entity, d.eventId ? `id ${d.eventId}` : ""].filter(Boolean).join(" · ");
        if (sub) what.append(el("div", sub, { class: "k-muted k-small" }));
      } else {
        what.append(el("span", "—", { class: "k-muted" }));
      }
      const why = el("td", d.result === "refused" ? (REFUSALS[d.message] ?? d.message ?? "—") : (d.message || "—"), { class: "k-small" });
      const from = el("td", d.address ?? "—", { class: "k-small" });
      const at = el("td");
      at.append(when(d.at));
      const action = el("td", null, { class: "k-actions" });
      const tr = el("tr");
      if (d.inspectable) {
        const b = el("button", "Details", { type: "button", class: "secondary k-small", "aria-expanded": "false" });
        b.addEventListener("click", () => this.inspect(d.id, b, tr));
        action.append(b);
      }
      tr.append(result, what, why, from, at, action);
      tbody.append(tr);
    }
    table.append(head, tbody);
    return table;
  }

  // inspect shows, in a row under tr, what the request sent and the event
  // made of it.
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
      r = await this.kigumi.fetch(`/received/${encodeURIComponent(id)}?${params}`, { headers: { Accept: "application/json" } });
      body = await r.json().catch(() => ({}));
    } catch (err) {
      cell.replaceChildren(el("p", `Couldn't load the request: ${err.message}. Try again.`, { class: "k-error", role: "alert" }));
      return;
    }
    if (!r.ok) {
      const msg = r.status === 403
        ? "You don't have permission to see what was sent to this incoming webhook. Ask its owners for access."
        : `Couldn't load the request: ${body?.error?.message ?? `HTTP ${r.status}`}.`;
      cell.replaceChildren(el("p", msg, { class: r.status === 403 ? "k-muted" : "k-error", role: "alert" }));
      return;
    }
    const x = body.exchange ?? {};
    const sent = el("section");
    sent.append(el("h3", "Request", { class: "k-subhead" }), headers(x.headers));
    if (body.result !== "refused") sent.append(pre(x.body));
    const parts = [sent];
    if (x.event) {
      const made = el("section");
      made.append(el("h3", "Event made", { class: "k-subhead" }), pre(x.event));
      parts.push(made);
    }
    if (x.truncated) parts.push(el("p", "Bodies longer than 16 KiB are cut.", { class: "k-muted k-small" }));
    cell.replaceChildren(...parts);
  }
}

if (!customElements.get("event-intake-received")) customElements.define("event-intake-received", Received);
