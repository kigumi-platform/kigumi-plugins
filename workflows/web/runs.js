// The runs of a catalog entity (catalog-entity-ui.v1), from every workflow
// engine: the Workflow runs card on the Overview, with the latest few, and the
// Runs tab, with every run page by page. Both ask this plugin's API through
// the kigumi context and are plain markup in their own light DOM, drawn with
// the kit, so the page can draw them (kit mode). They know no engine: a run
// says which it is of, and what may be done to it.

import { RUN } from "./run.js";
import { decidable, decideWait } from "./waits.js";
import { Cursors, pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";

const CARD = "workflows-runs-card";
const TAB = "workflows-runs-tab";
// TAB_ID is the tab's id in the extensions answer, so part of its address.
const TAB_ID = "runs";

const TONES = {
  queued: "k-tone-info",
  waiting: "k-tone-info",
  running: "k-tone-info",
  succeeded: "k-tone-ok",
  failed: "k-tone-danger",
  cancelled: "k-tone-warning",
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

// Runs not yet over: while one is shown the list is asked for more often.
const ACTIVE = new Set(["running", "queued", "waiting"]);

// ACTIONS are what a run's menu can offer, by the action's name: the engine
// says which of them the user may take on a run now, and nothing else is
// offered. Each has the question to confirm it with.
const ACTIONS = {
  stop: {
    title: "Stop",
    ask: { title: "Stop this run?", message: "Its running steps will be stopped.", confirm: "Stop", tone: "danger" },
    done: "Stop requested",
  },
  cancel: {
    title: "Cancel",
    ask: { title: "Cancel this queued run?", message: "It's removed from the queue and won't start.", confirm: "Cancel run", tone: "danger" },
    done: "Run cancelled",
  },
  retry: {
    title: "Retry",
    ask: { title: "Retry this run?", message: "Runs it again with the same parameters.", confirm: "Retry" },
    done: "Retry started",
  },
  rerun: {
    title: "Run again",
    ask: {
      title: "Run this workflow again?",
      message: "Starts a new run with the same parameters and the workflow version this run used.",
      confirm: "Run again",
      checkbox: { label: "Use the workflow as it is now", checked: false },
    },
    done: "New run started",
  },
  delete: {
    title: "Delete",
    ask: { title: "Delete this run?", message: "Its record and logs will be removed. This can't be undone.", confirm: "Delete", tone: "danger" },
    done: "Run deleted",
  },
};

// web says a link is a web address, as the plugin keeps it; never
// javascript: or the like.
const web = (href) => typeof href === "string" && /^https?:\/\//.test(href);

// engineName is what to call a run's engine.
const engineName = (r) => r.engineTitle ?? r.engine;

// menu draws a run's ⋮ menu: the link to the engine, when the run has one,
// then the actions the user may take, which act(action) does. It is null when
// there is nothing to offer.
function menu(r, act) {
  const panel = el("div");
  if (web(r.href)) panel.append(el("a", `Open in ${engineName(r)} ↗`, { href: r.href, target: "_blank", rel: "noopener" }));
  for (const name of r.actions ?? []) {
    const a = ACTIONS[name];
    if (!a) continue;
    const b = el("button", a.title, { type: "button" });
    b.addEventListener("click", () => act(name, r));
    panel.append(b);
  }
  if (!panel.children.length) return null;
  const summary = el("summary", null, { "aria-label": `Actions for run ${r.id}`, title: "Actions" });
  summary.append(dots());
  const d = el("details", null, { class: "k-menu" });
  d.append(summary, panel);
  return d;
}

// row draws a run. clocks gets what tick keeps current: how long ago it
// started and, until it ends, how long it has run. open, when given, shows
// the run when its name is clicked (else the name links to the engine, if it
// has a page); actions, when given, draws the run's menu cell.
function row(r, clocks, actions, open) {
  const start = date(r.startedAt);
  const end = date(r.finishedAt);
  let link;
  if (open) {
    link = el("a", r.title, { href: "#", title: "Show the run's steps" });
    // A plain click shows the run here.
    link.addEventListener("click", (e) => {
      e.preventDefault();
      open(r);
    });
  } else {
    link = web(r.href) ? el("a", r.title, { href: r.href, target: "_blank", rel: "noopener" }) : el("span", r.title);
  }
  const engine = el("span", engineName(r), { class: "k-badge" });
  // A run waiting for a person says so, in amber, glowing until decided.
  const waits = r.status === "waiting" && r.waits?.length;
  const status = waits
    ? el("span", "Waiting for approval", { class: "k-badge k-tone-warning k-pulse", title: r.waits.map((w) => w.prompt || w.title || w.step).join("; ") })
    : el("span", r.statusLabel || r.status, { class: `k-badge ${TONES[r.status] ?? ""}`.trim() });
  const started = start ? el("time", ago(start), { datetime: start.toISOString(), title: format(start) }) : "";
  const took = el("td", duration(start, end), end ? { title: `Ended ${format(end)}` } : {});
  const tr = el("tr");
  for (const cell of [link, engine, status, started]) {
    const td = el("td");
    td.append(cell);
    tr.append(td);
  }
  tr.append(took);
  if (actions) {
    const td = el("td", null, { class: "k-actions" });
    const m = actions(r);
    if (m) td.append(...[m].flat());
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
  for (const h of ["Workflow", "Engine", "Status", "Started", "Duration"]) head.append(el("th", h));
  head.append(el("th", null, { class: "k-actions", "aria-label": "Actions" }));
  const thead = el("thead");
  thead.append(head);
  const tbody = el("tbody");
  const t = el("table");
  t.append(thead, tbody);
  return [t, tbody];
}

// key tells a run from another: ids are the engine's, so only with it.
const key = (r) => `${r.engine}/${r.id}`;

// down is the note of the engines that did not answer, so the runs shown may
// lack theirs; null when all did.
function down(unavailable) {
  if (!unavailable?.length) return null;
  const names = unavailable.map((u) => u.title || u.engine);
  const list = names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)}` : names[0];
  const text = `${list} ${names.length > 1 ? "aren't" : "isn't"} responding, so some runs may be missing.`;
  return el("p", text, { class: "k-muted", role: "status" });
}

// RUN_CHANGED is the type of an engine's event that a run changed; SOON
// how long after one to ask, so a burst asks once; LIVE_POLL the seconds
// between asks while events arrive.
const RUN_CHANGED = /^[a-z0-9][a-z0-9-]*\.run\.changed\.v1$/;
const SOON = 300;
const LIVE_POLL = 60;

class Runs extends HTMLElement {
  #started = false;
  #runs = []; // shown, newest first
  #tbody = null;
  #none = null;
  #note = null; // the engines that are not responding
  #refresh = null;
  #timer = 0;
  #off = null; // stops hearing live events
  #soon = 0;
  #clocks = [];
  #clock = 0;
  #drawn = ""; // the runs the table shows, so an unchanged refresh keeps it
  #seen = null; // the pages seen, when paging
  #pager = null; // where the pager goes

  // limit is how many runs a page holds; more says whether to page.
  get limit() {
    return 5;
  }
  get more() {
    return false;
  }

  // onHash shows a run linked to while the page is open, such as from a
  // run started here or a link pasted into the address bar.
  #onHash = () => this.#openLinked();

  connectedCallback() {
    if (!this.kigumi) return;
    addEventListener("hashchange", this.#onHash);
    if (this.#started) {
      this.#listen();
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
    removeEventListener("hashchange", this.#onHash);
    this.#off?.();
    this.#off = null;
    clearTimeout(this.#soon);
    clearTimeout(this.#timer);
    clearInterval(this.#clock);
    this.#clock = 0;
  }

  async #page(cursor) {
    const k = this.kigumi;
    const q = new URLSearchParams({ entity: k.entityRef, limit: String(this.limit) });
    if (cursor) q.set("cursor", cursor);
    const r = await k.fetch(`/runs?${q}`, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
    return body;
  }

  // openLinked shows the run the page's link names (#run=<engine>/<id>), once:
  // the fragment goes, so reloading does not bring it back.
  #openLinked() {
    const m = /^#run=([^/]+)\/([^/]+)$/.exec(location.hash);
    if (!m || this.localName !== TAB || !this.kigumi.dialog?.open) return;
    history.replaceState(history.state, "", location.pathname + location.search);
    this.#open({ engine: decodeURIComponent(m[1]), id: decodeURIComponent(m[2]), title: "Workflow run" });
  }

  // open shows run r's steps in a dialog over the page.
  #open(r) {
    this.kigumi.dialog
      .open({ element: RUN, title: r.title, size: "full", data: { engine: r.engine, id: r.id } })
      .catch((err) => this.kigumi.notify?.(`Couldn't open the run: ${err.message}`, { tone: "danger" }));
  }

  // decideButtons are Approve and Reject for a run waiting at a step the
  // user can decide. One that asks for values, or has something to review,
  // opens the run, where they are.
  #decideButtons(r) {
    const w = decidable(r);
    if (!w) return [];
    const k = this.kigumi;
    const full = Boolean(w.inputs?.length || w.review) && k.dialog?.open;
    const button = (decision, label, cls) => {
      if (!(w.decisions ?? []).includes(decision)) return null;
      const b = el("button", label, { type: "button", class: `k-small${cls}` });
      b.addEventListener("click", async () => {
        if (full && decision === "approve") {
          this.#open(r);
          return;
        }
        const answer = await k.confirm(decision === "approve"
          ? { title: "Approve this run?", message: w.prompt || `It goes on past ${w.title || w.step}.`, confirm: "Approve" }
          : { title: "Reject this run?", message: `It stops at ${w.title || w.step} and doesn't go on.`, confirm: "Reject", tone: "danger" });
        if (!(typeof answer === "boolean" ? answer : answer?.confirmed)) return;
        b.disabled = true;
        try {
          await decideWait(k, r, w.step, { decision });
          k.notify?.(`${decision === "approve" ? "Approved" : "Rejected"}: ${r.title}`, { tone: "ok" });
          this.#tick();
        } catch (err) {
          b.disabled = false;
          k.notify?.(`Couldn't ${decision} it: ${err.message}`, { tone: "danger" });
        }
      });
      return b;
    };
    return [button("approve", full ? "Review" : "Approve", ""), button("reject", "Reject", " secondary")].filter(Boolean);
  }

  async #act(name, r) {
    const k = this.kigumi;
    const a = ACTIONS[name];
    for (const d of this.querySelectorAll("details.k-menu[open]")) d.open = false;
    // With a checkbox the answer is {confirmed, checked}; a page that does
    // not know checkboxes answers a boolean, the box left unticked.
    const answer = await k.confirm({ ...a.ask });
    const { confirmed, checked } = typeof answer === "boolean" ? { confirmed: answer, checked: false } : answer;
    if (!confirmed) return;
    const req = { entity: k.entityRef, action: name };
    if (a.ask.checkbox && checked) req.current = true;
    try {
      const res = await k.fetch(`/runs/${encodeURIComponent(r.engine)}/${encodeURIComponent(r.id)}/actions`, {
        method: "POST",
        headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify(req),
      });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body?.error?.message ?? `HTTP ${res.status}`);
      }
      k.notify?.(`${a.done}: ${r.title}`, { tone: "ok" });
      if (name === "delete") {
        this.#runs = this.#runs.filter((x) => key(x) !== key(r));
        this.#draw();
      }
      this.#tick();
    } catch (err) {
      k.notify?.(`${a.title} failed: ${err.message}`, { tone: "danger" });
    }
  }

  async #render() {
    let first;
    if (this.more) {
      // The page shown before a reload or Back, else the first; a cursor
      // the engines no longer take starts again at the first.
      this.#seen = new Cursors(`workflows.runs:${this.kigumi.entityRef}`);
      try {
        first = await this.#page(this.#seen.cursor());
      } catch (err) {
        if (this.#seen.page === 1) throw err;
        this.#seen.reset();
        first = await this.#page();
      }
      this.#seen.shown(this.#seen.page, first.items.length, first.nextCursor);
    } else {
      first = await this.#page();
    }
    this.#refresh = first.refresh ?? null;
    this.#runs = first.items;
    this.#note = el("div");
    this.#note.replaceChildren(...[down(first.unavailable)].filter(Boolean));
    const [t, tbody] = table();
    this.#tbody = tbody;
    this.#none = el("p", "No runs yet.", { class: "k-muted" });
    const parts = [this.#note, this.#none, t];
    if (this.more) {
      this.#pager = el("div");
      parts.push(this.#pager);
    } else {
      const all = el("p");
      const link = el("a", "All runs", { href: "#" });
      link.addEventListener("click", (e) => {
        e.preventDefault();
        const k = this.kigumi;
        k.navigate(k.entityPath(k.entityRef, `${k.plugin}/${TAB_ID}`));
      });
      all.append(link);
      parts.push(all);
    }
    this.replaceChildren(...parts);
    this.#draw();
    this.#listen();
    this.#schedule();
  }

  // listen asks again soon after an engine says a run of the entity
  // changed, or that some such news may have been missed (workflow.v1's
  // <engine>.run.changed.v1).
  #listen() {
    const events = this.kigumi.events;
    if (this.#off || !events?.on || !this.#tbody) return;
    this.#off = events.on("*", (e) => {
      if (!e.relist && !RUN_CHANGED.test(e.type)) return;
      clearTimeout(this.#soon);
      this.#soon = setTimeout(() => this.#tick(), SOON);
    });
  }

  // draw shows #runs, or says there are none.
  #draw() {
    // Unchanged runs keep their rows, so a click or an open menu isn't
    // lost to a refresh; only how long ago each started moves on.
    const drawn = JSON.stringify(this.#runs);
    if (drawn === this.#drawn && this.#tbody.childElementCount) {
      for (const t of this.#tbody.querySelectorAll("time[datetime]")) t.textContent = ago(new Date(t.dateTime));
      return;
    }
    this.#drawn = drawn;
    this.#none.hidden = this.#runs.length > 0;
    this.#tbody.closest("table").hidden = this.#runs.length === 0;
    this.#clocks = [];
    const actions = (r) => [...this.#decideButtons(r), menu(r, (name, run) => this.#act(name, run))].filter(Boolean);
    const open = this.kigumi.dialog?.open ? (r) => this.#open(r) : null;
    this.#tbody.replaceChildren(...this.#runs.map((r) => row(r, this.#clocks, actions, open)));
    this.#startClock();
    this.#drawPager();
  }

  // drawPager shows where the page is among those seen: an engine answers
  // a cursor to the next page, not a count, so the pages run on with "…".
  #drawPager() {
    const s = this.#seen;
    if (!this.#pager || !s) return;
    this.#pager.replaceChildren(s.pages === 1 && !s.more && s.page === 1 ? "" : pager({
      page: s.page, pages: s.pages, more: s.more, hasNext: s.page < s.pages,
      start: s.start(), count: this.#runs.length, label: "Pages of runs",
      on: { page: (p) => this.#go(p) },
    }));
  }

  // go shows page p, one seen or the one after them.
  async #go(p) {
    try {
      const page = await this.#page(this.#seen.cursor(p));
      this.#seen.shown(p, page.items.length, page.nextCursor);
      this.#runs = page.items;
      this.#note.replaceChildren(...[down(page.unavailable)].filter(Boolean));
      this.#draw();
      this.#schedule();
      this.scrollIntoView({ block: "start" });
    } catch (err) {
      this.kigumi.notify?.(`Couldn't load that page of runs: ${err.message}`, { tone: "danger" });
    }
  }

  // startClock keeps the times shown current, in the page alone: it never
  // asks the API.
  #startClock() {
    if (this.#clock || !this.#tbody) return;
    this.#clock = setInterval(() => tick(this.#clocks), 1000);
  }

  // schedule asks again after the time the engines hint, sooner while a shown
  // run is not over; never, without a hint. While live events arrive it
  // asks only every LIVE_POLL, in case one was lost.
  #schedule() {
    clearTimeout(this.#timer);
    if (!this.#refresh || !this.#tbody) return;
    const active = this.#runs.some((r) => ACTIVE.has(r.status));
    let secs = active ? this.#refresh.running : this.#refresh.idle;
    if (!secs) return;
    if (this.kigumi.events?.live === true) secs = Math.max(secs, LIVE_POLL);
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
      // The page shown, asked again.
      const page = await this.#page(this.#seen?.cursor());
      this.#refresh = page.refresh ?? this.#refresh;
      this.#note.replaceChildren(...[down(page.unavailable)].filter(Boolean));
      this.#seen?.shown(this.#seen.page, page.items.length, page.nextCursor);
      this.#runs = page.items;
      this.#draw();
    } catch (err) {
      console.warn(`${this.localName}: refresh failed:`, err);
    }
    this.#schedule();
  }
}

class RunsTab extends Runs {
  get limit() {
    return 25;
  }
  get more() {
    return true;
  }
}

if (!customElements.get(CARD)) customElements.define(CARD, Runs);
if (!customElements.get(TAB)) customElements.define(TAB, RunsTab);
