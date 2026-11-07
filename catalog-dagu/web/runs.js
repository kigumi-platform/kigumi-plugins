// The Dagu runs of a catalog entity (catalog-entity-ui.v1): the Workflow runs
// card on the Overview, with the latest few, and the Workflows tab, with
// every run page by page. Both ask this plugin's API through the kigumi
// context and are plain markup in their own light DOM, drawn with the kit,
// so the page can draw them (kit mode).

import { RUN } from "./run.js";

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

const SVG_NS = "http://www.w3.org/2000/svg";

// dots is the ⋮ of a row's menu, drawn inline: the kit draws no external
// sprites.
function dots() {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("fill", "currentColor");
  svg.setAttribute("aria-hidden", "true");
  for (const cy of [5, 12, 19]) {
    const c = document.createElementNS(SVG_NS, "circle");
    c.setAttribute("cx", "12");
    c.setAttribute("cy", String(cy));
    c.setAttribute("r", "1.6");
    svg.append(c);
  }
  return svg;
}

// Runs that failed in some way, which Retry runs again in place.
const RETRYABLE = new Set(["failed", "aborted", "partially_succeeded", "rejected"]);

// ACTIONS are what a run's menu offers, with when: the permission the user
// needs (from /permissions), the run's statuses and a confirm question.
const ACTIONS = [
  { action: "stop", title: "Stop", perm: "stop", when: (s) => s === "running" || s === "waiting",
    ask: { title: "Stop this run?", message: "Dagu stops its running steps.", confirm: "Stop", tone: "danger" }, done: "Stop requested" },
  { action: "cancel", title: "Cancel", perm: "stop", when: (s) => s === "queued",
    ask: { title: "Cancel this queued run?", message: "It leaves the queue and does not start.", confirm: "Cancel run", tone: "danger" }, done: "Run cancelled" },
  { action: "retry", title: "Retry", perm: "start", when: (s) => RETRYABLE.has(s),
    ask: { title: "Retry this run?", message: "Dagu runs it again under the same run id, with the same parameters.", confirm: "Retry" }, done: "Retry started" },
  { action: "rerun", title: "Run again", perm: "start", when: (s) => !ACTIVE.has(s),
    ask: { title: "Run this workflow again?", message: "A new run starts with the same parameters (Dagu's reschedule), of the workflow as it was for this run.", confirm: "Run again",
      checkbox: { label: "Use the workflow file as it is now", checked: false } }, done: "New run started" },
  { action: "delete", title: "Delete", perm: "delete", when: (s) => !ACTIVE.has(s),
    ask: { title: "Delete this run?", message: "Its record and logs are removed from Dagu. This cannot be undone.", confirm: "Delete", tone: "danger" }, done: "Run deleted" },
];

// menu draws a run's ⋮ menu: the link to Dagu, then the actions allowed
// for its status that act(action) does.
function menu(r, allowed, act) {
  const panel = el("div");
  panel.append(el("a", "Open in Dagu", { href: r.url, target: "_blank", rel: "noopener" }));
  for (const a of ACTIONS) {
    if (!allowed[a.perm] || !a.when(r.status)) continue;
    const b = el("button", a.title, { type: "button" });
    b.addEventListener("click", () => act(a, r));
    panel.append(b);
  }
  const summary = el("summary", null, { "aria-label": `Actions for run ${r.id}`, title: "Actions" });
  summary.append(dots());
  const d = el("details", null, { class: "k-menu" });
  d.append(summary, panel);
  return d;
}

// row draws a run. clocks gets what tick keeps current: how long ago it
// started and, until it ends, how long it has run. open, when given, shows
// the run when its name is clicked (else the name links to Dagu); actions,
// when given, draws the run's menu cell.
function row(r, clocks, actions, open) {
  const start = date(r.startedAt);
  const end = date(r.finishedAt);
  const link = open ? el("a", r.dag, { href: r.url, title: "Show the run's steps" }) : el("a", r.dag, { href: r.url, target: "_blank", rel: "noopener" });
  // A plain click shows the run here; with a modifier the browser opens
  // Dagu's page as for any link.
  if (open) {
    link.addEventListener("click", (e) => {
      if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      open(r);
    });
  }
  const status = el("span", r.status.replaceAll("_", " "), { class: `k-badge ${TONES[r.status] ?? ""}`.trim() });
  const started = start ? el("time", ago(start), { datetime: start.toISOString(), title: start.toLocaleString() }) : "";
  const took = el("td", duration(start, end), end ? { title: `Ended ${end.toLocaleString()}` } : {});
  const tr = el("tr");
  for (const cell of [link, status, started]) {
    const td = el("td");
    td.append(cell);
    tr.append(td);
  }
  tr.append(took);
  if (actions) {
    const td = el("td", null, { class: "k-actions" });
    td.append(actions(r));
    tr.append(td);
  }
  if (start) clocks?.push({ started, took: end ? null : took, start });
  return tr;
}

// tick brings the clocks up to date, changing only text that differs.
function tick(clocks) {
  const set = (node, text) => node.textContent !== text && (node.textContent = text);
  for (const c of clocks) {
    set(c.started, ago(c.start));
    if (c.took) set(c.took, duration(c.start, null));
  }
}

function table() {
  const head = el("tr");
  for (const h of ["Workflow", "Status", "Started", "Duration"]) head.append(el("th", h));
  head.append(el("th", null, { class: "k-actions", "aria-label": "Actions" }));
  const thead = el("thead");
  thead.append(head);
  const tbody = el("tbody");
  const t = el("table");
  t.append(thead, tbody);
  return [t, tbody];
}

// Runs not yet over: while one is shown the list is asked for more often.
const ACTIVE = new Set(["running", "queued", "waiting", "not_started"]);

class Runs extends HTMLElement {
  #started = false;
  #runs = []; // shown, newest first
  #tbody = null;
  #none = null;
  #refresh = { idle: 0, running: 0 };
  #timer = 0;
  #clocks = [];
  #clock = 0;
  #allowed = { start: false, stop: false, delete: false };

  // limit is how many runs a page holds; more says whether to page.
  get limit() {
    return 5;
  }
  get more() {
    return false;
  }

  connectedCallback() {
    if (!this.kigumi) return;
    if (this.#started) {
      this.#schedule();
      this.#startClock();
      return;
    }
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.#render().then(() => this.#openLinked()).catch((err) => {
      console.error(`${this.localName}:`, err);
      this.replaceChildren(el("p", `No workflow runs (${err.message}).`, { class: "k-muted" }));
    });
  }

  disconnectedCallback() {
    clearTimeout(this.#timer);
    clearInterval(this.#clock);
    this.#clock = 0;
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

  // permissions asks what the user may do to the runs; on failure nothing,
  // so the menus offer only the link.
  async #permissions() {
    const k = this.kigumi;
    try {
      const r = await k.fetch(`/permissions?${new URLSearchParams({ ref: k.entityRef })}`, { headers: { Accept: "application/json" } });
      if (r.ok) this.#allowed = await r.json();
    } catch (err) {
      console.warn(`${this.localName}: cannot read permissions:`, err);
    }
  }

  // openLinked shows the run the page's link names (#run=<dag>/<id>), once:
  // the fragment goes, so reloading does not bring it back.
  #openLinked() {
    const m = /^#run=([^/]+)\/([^/]+)$/.exec(location.hash);
    if (!m || this.localName !== TAB || !this.kigumi.dialog?.open) return;
    history.replaceState(history.state, "", location.pathname + location.search);
    this.#open({ dag: decodeURIComponent(m[1]), id: m[2] });
  }

  // open shows run r's steps in a dialog over the page.
  #open(r) {
    this.kigumi.dialog
      .open({ element: RUN, title: r.dag, size: "full", data: { dag: r.dag, id: r.id } })
      .catch((err) => this.kigumi.notify?.(`Cannot show the run: ${err.message}`, { tone: "danger" }));
  }

  async #act(a, r) {
    const k = this.kigumi;
    for (const d of this.querySelectorAll("details.k-menu[open]")) d.open = false;
    // With a checkbox the answer is {confirmed, checked}; a page that does
    // not know checkboxes answers a boolean, the box left unticked.
    const answer = await k.confirm({ ...a.ask });
    const { confirmed, checked } = typeof answer === "boolean" ? { confirmed: answer, checked: false } : answer;
    if (!confirmed) return;
    const req = { ref: k.entityRef, dag: r.dag, id: r.id, action: a.action };
    if (a.ask.checkbox && checked) req.current = true;
    try {
      const res = await k.fetch("/actions", {
        method: "POST",
        headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify(req),
      });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body?.error?.message ?? `HTTP ${res.status}`);
      }
      k.notify?.(`${a.done}: ${r.dag}`, { tone: "ok" });
      if (a.action === "delete") {
        this.#runs = this.#runs.filter((x) => x.id !== r.id || x.dag !== r.dag);
        this.#draw();
      }
      this.#tick();
    } catch (err) {
      k.notify?.(`${a.title} failed: ${err.message}`, { tone: "danger" });
    }
  }

  async #render() {
    const [first] = await Promise.all([this.#page(), this.#permissions()]);
    this.#refresh = first.refresh ?? this.#refresh;
    if (!first.selector) {
      this.replaceChildren(el("p", "This entity has none of the fields its Dagu labels are made of.", { class: "k-muted" }));
      return;
    }
    const labels = el("p", null, { class: "k-muted" });
    labels.append("Runs labelled ", el("code", first.selector.replaceAll(",", ", ")));
    this.#runs = first.runs;
    const [t, tbody] = table();
    this.#tbody = tbody;
    this.#none = el("p", "No runs yet.", { class: "k-muted" });
    const parts = [this.#none, t];
    if (this.more) {
      parts.unshift(labels);
      if (first.next) parts.push(this.#loadMore(first.next));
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
    this.#draw();
    this.#schedule();
  }

  // draw shows #runs, or says there are none.
  #draw() {
    this.#none.hidden = this.#runs.length > 0;
    this.#tbody.closest("table").hidden = this.#runs.length === 0;
    this.#clocks = [];
    const actions = (r) => menu(r, this.#allowed, (a, run) => this.#act(a, run));
    const open = this.kigumi.dialog?.open ? (r) => this.#open(r) : null;
    this.#tbody.replaceChildren(...this.#runs.map((r) => row(r, this.#clocks, actions, open)));
    this.#startClock();
  }

  // startClock keeps the times shown current, in the page alone: it never
  // asks the API.
  #startClock() {
    if (this.#clock || !this.#tbody) return;
    this.#clock = setInterval(() => tick(this.#clocks), 1000);
  }

  // schedule asks again after the configured time, sooner while a shown
  // run is not over.
  #schedule() {
    clearTimeout(this.#timer);
    const active = this.#runs.some((r) => ACTIVE.has(r.status));
    const secs = active && this.#refresh.running ? this.#refresh.running : this.#refresh.idle;
    if (!secs || !this.#tbody) return;
    this.#timer = setTimeout(() => this.#tick(), secs * 1000);
  }

  async #tick() {
    if (!this.isConnected) return;
    // Redrawing would close a run's open menu; ask again later.
    if (this.querySelector("details.k-menu[open]")) {
      this.#schedule();
      return;
    }
    try {
      const page = await this.#page();
      // The newest page replaces the runs it covers; older ones loaded
      // with Load more stay below it.
      const ids = new Set(page.runs.map((r) => r.id));
      const oldest = page.runs.at(-1)?.startedAt ?? "";
      const older = this.more ? this.#runs.filter((r) => !ids.has(r.id) && (r.startedAt ?? "") < oldest) : [];
      this.#runs = [...page.runs, ...older];
      this.#draw();
    } catch (err) {
      console.warn(`${this.localName}: refresh failed:`, err);
    }
    this.#schedule();
  }

  #loadMore(next) {
    const p = el("p");
    const button = el("button", "Load more", { type: "button", class: "secondary" });
    button.addEventListener("click", async () => {
      button.disabled = true;
      try {
        const page = await this.#page(next);
        const seen = new Set(this.#runs.map((r) => r.id));
        this.#runs.push(...page.runs.filter((r) => !seen.has(r.id)));
        this.#draw();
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
