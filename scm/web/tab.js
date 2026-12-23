// The Pull requests and Branches tabs (catalog-entity-ui.v1), read from
// the git host through the plugin's own API as the signed-in user:
//
// - on a Repository's page, its pull requests and its branches;
// - on the page of an entity kept in repositories (spec.repositories),
//   such as a component in a monorepo, the pull requests that change its
//   folder, one section for each repository.
//
// The plugin checks every read against the Repository; the page only says
// which. Plain markup in their own light DOM, drawn with the kit, so the
// page can draw them (kit mode).

import { Cursors, pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";

const PAGE = 25;

// MAX_SOURCES is the most repositories an entity's tab shows.
const MAX_SOURCES = 5;

const STATES = [
  ["open", "Open"],
  ["closed", "Closed and merged"],
  ["all", "All"],
];

const TONES = { open: "k-tone-ok", merged: "k-tone-info", closed: "k-tone-warning" };

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

function ago(d) {
  const secs = Math.round((d.getTime() - Date.now()) / 1000);
  for (const [unit, size] of [["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (Math.abs(secs) >= size) return relative.format(Math.round(secs / size), unit);
  }
  return relative.format(secs, "second");
}

function when(s) {
  const d = s ? new Date(s) : null;
  if (!d || Number.isNaN(d.getTime())) return "";
  return el("time", ago(d), { datetime: d.toISOString(), title: format(d) });
}

// web is whether u is an http(s) address, the only links taken from a host.
function web(u) {
  try {
    return ["http:", "https:"].includes(new URL(u).protocol);
  } catch {
    return false;
  }
}

// problem is what to tell the user about an answer that failed.
function problem(status, body, what) {
  const code = body?.error?.code;
  if (status === 403) return `You don't have permission to see this repository's ${what}. Ask its owners for access.`;
  if (code === "no_host") return `This repository's git host isn't set up in kigumi, so its ${what} can't be shown. Ask an administrator.`;
  if (status === 404) return "The git host doesn't have this repository, or kigumi's credential can't see it. Check its URL.";
  if (status === 429) return "The git host is busy. Try again in a minute.";
  if (status >= 500) return `Couldn't load ${what}: the git host can't be reached right now. Try again.`;
  return `Couldn't load ${what}: ${body?.error?.message ?? `HTTP ${status}`}. Try again.`;
}

function thead(...names) {
  const head = el("thead");
  const tr = el("tr");
  for (const h of names) tr.append(el("th", h, { scope: "col" }));
  head.append(tr);
  return head;
}

// CHECKS are a pull request's checks, all its head commit's statuses
// together, as the page says them.
const CHECKS = {
  success: { label: "Passing", tone: "k-tone-ok" },
  failure: { label: "Failing", tone: "k-tone-danger" },
  pending: { label: "Running", tone: "k-tone-warning" },
};

// onHost is a link out to the git host, saying which one on hover.
function onHost(content, href, host) {
  const a = el("a", null, { href, target: "_blank", rel: "noopener noreferrer", title: `Open on ${host || "the git host"}` });
  a.append(content);
  return a;
}

function prTable(items, host) {
  const table = el("table", null, { class: "k-middle" });
  table.append(thead("Pull request", "State", "Checks", "Branches", "Author", "Updated"));
  const tbody = el("tbody");
  for (const pr of items) {
    const title = el("td");
    const label = `#${pr.number} ${pr.title}`;
    title.append(web(pr.href) ? onHost(label, pr.href, host) : label);
    const state = el("td");
    state.append(el("span", pr.state, { class: `k-badge ${TONES[pr.state] ?? ""}`.trim() }));
    if (pr.draft) state.append(" ", el("span", "draft", { class: "k-badge" }));
    const checks = el("td");
    if (pr.checks && pr.checks !== "none") {
      checks.append(el("span", CHECKS[pr.checks]?.label ?? pr.checks, { class: `k-badge ${CHECKS[pr.checks]?.tone ?? ""}`.trim() }));
    } else {
      checks.append(el("span", pr.checks === "none" ? "None" : "—", { class: "k-muted" }));
    }
    const branches = el("td", null, { class: "k-small" });
    if (pr.source || pr.target) branches.append(el("code", pr.source || "?"), " → ", el("code", pr.target || "?"));
    const updated = el("td");
    updated.append(when(pr.updatedAt));
    const tr = el("tr");
    tr.append(title, state, checks, branches, el("td", pr.author ?? ""), updated);
    tbody.append(tr);
  }
  table.append(tbody);
  return table;
}

function branchTable(items, host) {
  const table = el("table", null, { class: "k-middle" });
  table.append(thead("Branch", "Last commit"));
  const tbody = el("tbody");
  for (const b of items) {
    const td = el("td");
    const name = el("code", b.name);
    td.append(web(b.href) ? onHost(name, b.href, host) : name);
    if (b.default) td.append(" ", el("span", "default", { class: "k-badge k-tone-info" }));
    if (b.protected) td.append(" ", el("span", "protected", { class: "k-badge" }));
    const changed = el("td");
    changed.append(b.changedAt ? when(b.changedAt) : el("span", "—", { class: "k-muted" }));
    const tr = el("tr");
    tr.append(td, changed);
    tbody.append(tr);
  }
  table.append(tbody);
  return table;
}

// List is one list of what the host has of a Repository, page by page,
// drawn into box: what it is of, the API path, its query and its table.
class List {
  constructor(kigumi, box, { what, path, query, table, empty }) {
    Object.assign(this, { kigumi, box, what, path, query, table, empty });
    this.cursors = null;
  }

  #cursorsFor(q) {
    const key = `scm:${this.path}:${this.kigumi.entityRef}:${new URLSearchParams(q)}`;
    if (this.cursors?.key !== key) {
      this.cursors = new Cursors(key);
      this.cursors.key = key;
    }
    return this.cursors;
  }

  // load draws page p (the one shown, by default) and answers when it was
  // read from the host.
  async load(p) {
    const q = this.query();
    const c = this.#cursorsFor(q);
    if (p) c.page = p;
    if (!this.box.childElementCount) this.box.replaceChildren(el("p", "Loading…", { class: "k-muted", role: "status" }));
    const params = new URLSearchParams({ ...q, limit: String(PAGE) });
    const cursor = c.cursor();
    if (cursor) params.set("cursor", cursor);
    let r, body;
    try {
      r = await this.kigumi.fetch(`${this.path}?${params}`, { headers: { Accept: "application/json" } });
      body = await r.json().catch(() => ({}));
    } catch (err) {
      this.box.replaceChildren(el("p", `Couldn't load ${this.what}: ${err.message}. Try again.`, { class: "k-error", role: "alert" }));
      return "";
    }
    if (!r.ok) {
      if (r.status === 400 && body?.error?.code === "bad_cursor" && c.page > 1) {
        c.reset();
        return this.load(1);
      }
      this.box.replaceChildren(el("p", problem(r.status, body, this.what), { class: r.status === 403 ? "k-muted" : "k-error", role: "alert" }));
      return "";
    }
    const items = body.items ?? [];
    c.shown(c.page, items.length, body.nextCursor);
    const parts = [items.length ? this.table(items, body.hostTitle) : el("p", c.page > 1 ? `No more ${this.what}.` : this.empty(), { class: "k-muted" })];
    if (body.scanned >= 100) parts.push(el("p", `Of the newest ${body.scanned} pull requests.`, { class: "k-muted k-small" }));
    if (items.length && (c.page > 1 || c.pages > 1)) {
      parts.push(pager({
        page: c.page, pages: c.pages, more: c.more, hasNext: c.page < c.pages,
        start: c.start(), count: items.length, label: `Pages of ${this.what}`,
        on: { page: (n) => this.load(n) },
      }));
    }
    this.box.replaceChildren(...parts);
    return body.updatedAt ?? "";
  }
}

// Tab is a tab's toolbar (its filters, Refresh and when it was read)
// above its lists.
class Tab extends HTMLElement {
  #started = false;
  lists = [];
  bar = el("div", null, { class: "k-toolbar" });

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.setup();
    this.refresh();
  }

  disconnectedCallback() {
    this.#started = false;
  }

  filters() { return []; }

  async refresh(page) {
    const updated = await Promise.all(this.lists.map((l) => l.load(page)));
    const button = el("button", "Refresh", { type: "button", class: "secondary" });
    button.addEventListener("click", () => this.refresh());
    const parts = [...this.filters(), button];
    const oldest = updated.filter(Boolean).sort()[0];
    if (oldest) {
      const u = el("span", "Updated ", { class: "k-muted k-small" });
      u.append(when(oldest));
      parts.push(u);
    }
    this.bar.replaceChildren(...parts);
  }
}

// sources are the repositories an entity is kept in, each with its folder
// and its Repository's full ref from the entity's usesRepository
// relations, at most MAX_SOURCES.
function sources(entity) {
  const targets = (entity?.relations ?? []).filter((r) => r.type === "usesRepository").map((r) => String(r.targetRef).toLowerCase());
  const out = [];
  for (const s of entity?.spec?.repositories ?? []) {
    const raw = String(s?.repository ?? "").toLowerCase().replace(/^repository:/, "");
    const ref = targets.find((t) => t === `repository:${raw}` || t.endsWith(`/${raw}`));
    if (ref && !out.some((o) => o.ref === ref && o.path === (s.path ?? ""))) out.push({ ref, path: s.path ?? "" });
  }
  return out.slice(0, MAX_SOURCES);
}

class PullRequests extends Tab {
  state = "open";

  setup() {
    const ref = this.kigumi.entityRef;
    const make = (box, repo, folder) => new List(this.kigumi, box, {
      what: "pull requests",
      path: "/pullrequests",
      query: () => ({ ref: repo, state: this.state, ...(folder ? { path: folder } : {}) }),
      table: prTable,
      empty: () => (this.state === "open" ? "No open pull requests." : "No pull requests."),
    });
    if (ref.startsWith("repository:")) {
      const box = el("div");
      this.lists = [make(box, ref, "")];
      this.replaceChildren(this.bar, box);
      return;
    }
    const found = sources(this.kigumi.entity);
    if (!found.length) {
      this.replaceChildren(el("p", "This entity doesn't name a repository it's kept in, so there are no pull requests to show.", { class: "k-muted" }));
      return;
    }
    const parts = [this.bar];
    for (const s of found) {
      const box = el("div");
      const head = el("h2", null, { class: "k-subhead" });
      const name = s.ref.slice(s.ref.indexOf("/") + 1);
      const href = this.kigumi.entityPath?.(s.ref);
      const link = el("kigumi-entity-ref", null, { ref: s.ref });
      link.append(href ? el("a", name, { href }) : name);
      head.append(link);
      if (s.path) head.append(" ", el("code", s.path));
      const section = el("section");
      section.append(head, box);
      parts.push(section);
      this.lists.push(make(box, s.ref, s.path));
    }
    this.replaceChildren(...parts);
  }

  filters() {
    if (!this.lists.length) return [];
    const label = el("label", "Show ", { class: "k-small" });
    const select = el("select", null, { "aria-label": "Which pull requests" });
    for (const [v, t] of STATES) {
      const o = el("option", t, { value: v });
      if (v === this.state) o.setAttribute("selected", "");
      select.append(o);
    }
    select.addEventListener("change", () => {
      this.state = select.value;
      this.refresh(1);
    });
    label.append(select);
    return [label];
  }
}

class Branches extends Tab {
  setup() {
    const box = el("div");
    this.lists = [new List(this.kigumi, box, {
      what: "branches", path: "/branches", query: () => ({ ref: this.kigumi.entityRef }), table: branchTable, empty: () => "No branches.",
    })];
    this.replaceChildren(this.bar, box);
  }
}

if (!customElements.get("scm-pull-requests")) customElements.define("scm-pull-requests", PullRequests);
if (!customElements.get("scm-branches")) customElements.define("scm-branches", Branches);
