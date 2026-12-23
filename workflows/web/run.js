// One run, shown in a dialog over the entity page (kigumi.dialog.open with
// {engine, id}): its steps as a graph or a timeline, or their logs (see
// logs.js), and the details of the step picked, or of the run when none is.
// It knows no engine: what only an engine has, such as a step's command, comes
// as labelled facts to show. The dialog's element runs in a frame of its own,
// so it brings its own styles, built on the kit's colours.

import { LOG_STYLE, LogView } from "./logs.js";
import { waitPanel } from "./waits.js";
import { format } from "/_kigumi/ui/time.js";

export const RUN = "workflows-run";

const TONES = {
  running: "info",
  queued: "info",
  waiting: "info",
  succeeded: "ok",
  failed: "danger",
  cancelled: "warning",
  skipped: "muted",
  not_started: "muted",
};
const ACTIVE = new Set(["running", "queued", "waiting", "not_started"]);

// Graph geometry, in pixels.
const NODE_W = 200;
const NODE_H = 52;
const GAP_X = 56;
const GAP_Y = 18;
const WAY_H = 10; // the room an edge takes passing a column
const PAD = 24;

// Zoom: its bounds, and how much a notch changes it.
const ZOOM_MIN = 0.25;
const ZOOM_MAX = 2;
const ZOOM_STEP = 1.2;

const STYLE = `
workflows-run { display: block; }
/* The dialog's frame is the viewport; its body is padded 1rem. */
.run { display: grid; grid-template-rows: auto auto 1fr; height: calc(100vh - 2rem); min-height: 0; font-size: .9rem; }
.run-head { display: flex; flex-wrap: wrap; align-items: center; gap: .5rem 1.25rem; padding: .25rem 0 .9rem; border-bottom: 1px solid var(--k-line); }
.run-head .facts { display: flex; flex-wrap: wrap; gap: .25rem 1.25rem; color: var(--k-muted); }
.run-head .facts b { color: var(--k-fg); font-weight: 500; }
.run-head .spacer { flex: 1; }
.run-error { margin: .75rem 0 0; }
.run-body { display: grid; grid-template-columns: minmax(0, 1fr) 22rem; min-height: 0; }
.run-main { display: grid; grid-template-rows: auto 1fr; min-height: 0; border-right: 1px solid var(--k-line); }
.run-tools { display: flex; align-items: center; gap: .75rem; padding: .75rem 1rem .75rem 0; }
.run-tools .seg { display: inline-flex; border: 1px solid var(--k-line); border-radius: var(--k-radius); overflow: hidden; }
.run-tools .seg button { margin: 0; padding: .3rem .8rem; border: 0; border-radius: 0; background: none; color: var(--k-muted); font: inherit; font-size: .85rem; cursor: pointer; filter: none; }
.run-tools .seg button[aria-pressed="true"] { background: var(--k-soft); color: var(--k-fg); }
.run-tools .legend { margin-left: auto; color: var(--k-muted); font-size: .8rem; }
.run-tools .toggle { display: inline-flex; align-items: center; gap: .4rem; margin: 0; padding: .3rem .6rem; font: inherit; font-size: .85rem; color: var(--k-muted); background: none; border: 1px solid var(--k-line); border-radius: var(--k-radius); cursor: pointer; filter: none; }
.run-tools .toggle[aria-expanded="true"] { color: var(--k-fg); background: var(--k-soft); }
.run-tools .toggle svg { width: 1rem; height: 1rem; fill: none; stroke: currentColor; stroke-width: 1.6; }
.stage { position: relative; display: grid; min-height: 0; }
.stage[hidden] { display: none; }
/* The hint is hidden but keeps its room, so Details stays put. */
.run-tools .legend[hidden] { display: inline; visibility: hidden; }
.run-main > .logs { margin: 0 1rem 1rem 0; }
.run-body.closed .run-main > .logs { margin-right: 0; }
.side .title-row { display: flex; align-items: center; gap: .5rem; }
.side .title-row h3 { flex: 1; margin: 0; }
.side .logs-link { display: inline-flex; align-items: center; gap: .35rem; margin: 0; padding: .2rem .55rem; font: inherit; font-size: .8rem; color: var(--k-fg); background: none; border: 1px solid var(--k-line); border-radius: var(--k-radius); cursor: pointer; filter: none; }
.side .logs-link:hover { background: var(--k-soft); }
.side .logs-link svg { width: 1rem; height: 1rem; fill: none; stroke: currentColor; stroke-width: 1.6; stroke-linecap: round; stroke-linejoin: round; }

.zoom { position: absolute; right: .75rem; bottom: .75rem; display: inline-flex; align-items: center; background: var(--k-surface, var(--k-bg)); border: 1px solid var(--k-line); border-radius: var(--k-radius); box-shadow: 0 2px 8px rgb(0 0 0 / .12); overflow: hidden; }
.zoom button { min-width: 2rem; margin: 0; padding: .3rem .55rem; font: inherit; font-size: .85rem; color: var(--k-fg); background: none; border: 0; border-radius: 0; cursor: pointer; filter: none; }
.zoom button:hover:enabled { background: var(--k-soft); }
.zoom button:disabled { color: var(--k-muted); opacity: .6; cursor: default; }
.zoom .level { min-width: 3.4rem; font-variant-numeric: tabular-nums; }
.zoom[hidden] { display: none; }
.run-canvas.panning { cursor: grabbing; user-select: none; }
.run-canvas { position: relative; display: flex; overflow: auto; min-height: 0; background-image: radial-gradient(color-mix(in oklab, var(--k-line) 80%, transparent) 1px, transparent 1px); background-size: 18px 18px; border-radius: var(--k-radius); }
.run-canvas:focus-visible { outline: 2px solid var(--k-primary); outline-offset: -2px; }
.fit { margin: auto; }
.graph { position: relative; }
.graph > svg { position: absolute; inset: 0; overflow: visible; pointer-events: none; }
.edge { fill: none; stroke: color-mix(in oklab, var(--k-muted) 55%, transparent); stroke-width: 1.5; }
.edge.done { stroke: color-mix(in oklab, var(--k-ok) 70%, transparent); }
.edge.lit { stroke: var(--k-primary); stroke-width: 2; }
.edge { transition: opacity .12s; }
.fit.focus .node:not(.on) { opacity: .3; }
.fit.focus .edge:not(.lit) { opacity: .12; }
.node { position: absolute; box-sizing: border-box; width: ${NODE_W}px; height: ${NODE_H}px; display: flex; align-items: center; gap: .55rem; margin: 0; padding: 0 .75rem; text-align: left; font: inherit; font-size: .875rem; color: var(--k-fg); background: light-dark(var(--k-surface, var(--k-bg)), color-mix(in oklab, var(--k-surface, var(--k-bg)), white 5%)); border: 1px solid light-dark(color-mix(in oklab, var(--k-fg) 13%, transparent), color-mix(in oklab, var(--k-fg) 16%, transparent)); border-radius: 8px; cursor: pointer; filter: none; transition: border-color .15s, opacity .12s; }
.node:hover { border-color: color-mix(in oklab, var(--k-primary) 60%, transparent); }
.node.t-danger { border-color: color-mix(in oklab, var(--k-danger) 50%, transparent); }
.node.spin { border-color: color-mix(in oklab, var(--k-info) 55%, transparent); }
.node[aria-pressed="true"] { border-color: var(--k-primary); box-shadow: 0 0 0 3px color-mix(in oklab, var(--k-primary) 22%, transparent); }
.node .icon { flex: none; width: 16px; height: 16px; color: var(--tone); }
.node .text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: .1rem; }
.node .line { display: flex; align-items: baseline; gap: .5rem; }
.node .name { flex: 1; min-width: 0; overflow: hidden; text-align: left; text-overflow: ellipsis; white-space: nowrap; font-weight: 500; }
.node .desc { overflow: hidden; color: var(--k-muted); font-size: .75rem; text-overflow: ellipsis; white-space: nowrap; }
.node .time { flex: none; color: var(--k-muted); font-size: .75rem; font-variant-numeric: tabular-nums; }
.node.t-danger .name { color: var(--k-danger); }
.node.spin .icon { animation: spin 1s linear infinite; }
.sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
.node.faded { opacity: .6; }
.node.faded .name { font-weight: 400; color: var(--k-muted); }
@keyframes spin { to { transform: rotate(360deg); } }
.node.waits { border-color: var(--k-warning); animation: waits 1.6s ease-in-out infinite; }
@keyframes waits { 50% { box-shadow: 0 0 0 4px color-mix(in oklab, var(--k-warning) 30%, transparent); } }
@media (prefers-reduced-motion: reduce) { .node.waits, .node.spin .icon { animation: none; } }
.wf-wait pre.wf-review { max-height: 16rem; overflow: auto; margin: .5rem 0; }
.t-info { --tone: var(--k-info); } .t-ok { --tone: var(--k-ok); } .t-danger { --tone: var(--k-danger); } .t-warning { --tone: var(--k-warning); } .t-muted { --tone: color-mix(in oklab, var(--k-muted) 60%, transparent); }
.handlers { display: flex; flex-wrap: wrap; align-items: center; gap: .5rem; padding: 0 0 1rem ${PAD}px; color: var(--k-muted); font-size: .8rem; }
.handlers .node { position: static; width: auto; max-width: ${NODE_W}px; }
.timeline { flex: 1; align-self: start; display: grid; grid-template-columns: minmax(8rem, 12rem) 1fr; align-items: center; gap: .35rem 1rem; padding: .5rem 1rem 1rem 0; }
.timeline .axis { grid-column: 2; position: relative; height: 1.2rem; color: var(--k-muted); font-size: .75rem; border-bottom: 1px solid var(--k-line); }
.timeline .axis span { position: absolute; transform: translateX(-50%); white-space: nowrap; }
.timeline .label { overflow: hidden; margin: 0; padding: .25rem .4rem; text-align: left; text-overflow: ellipsis; white-space: nowrap; font: inherit; color: var(--k-fg); background: none; border: 0; border-radius: var(--k-radius); cursor: pointer; filter: none; }
.timeline .label[aria-pressed="true"] { background: var(--k-soft); }
.timeline .lane { position: relative; height: 1.4rem; background: var(--k-soft); border-radius: 999px; cursor: pointer; }
.timeline .bar { position: absolute; top: 0; bottom: 0; min-width: 4px; background: var(--tone); border-radius: 999px; }
.timeline .bar.active { background: repeating-linear-gradient(45deg, var(--tone) 0 8px, color-mix(in oklab, var(--tone) 70%, transparent) 8px 16px); }
.run-body.closed { grid-template-columns: minmax(0, 1fr); }
.run-body.closed .run-main { border-right: 0; }
.run-body.closed .side { display: none; }
.side { overflow: auto; min-height: 0; padding: 1rem 0 1rem 1.25rem; }
.side h3 { display: flex; align-items: center; gap: .5rem; margin: 0 0 .25rem; font-size: 1.05rem; }
.side h4 { margin: 1.25rem 0 .4rem; color: var(--k-muted); font-size: .72rem; font-weight: 600; letter-spacing: .05em; text-transform: uppercase; }
.side dl { display: grid; grid-template-columns: max-content 1fr; gap: .3rem .9rem; margin: 0; }
.side dt { color: var(--k-muted); }
.side dd { margin: 0; overflow-wrap: anywhere; }
.side pre { margin: 0; padding: .6rem .7rem; max-height: 16rem; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; font-size: .8rem; background: var(--k-soft); border-radius: var(--k-radius); }
.side .chips { display: flex; flex-wrap: wrap; gap: .35rem; }
.side .chip { margin: 0; padding: .1rem .5rem; font: inherit; font-size: .8rem; color: var(--k-fg); background: var(--k-soft); border: 1px solid var(--k-line); border-radius: 999px; cursor: pointer; filter: none; }
.side .back { margin: 0 0 .75rem; padding: 0; font: inherit; font-size: .85rem; color: var(--k-primary); background: none; border: 0; cursor: pointer; filter: none; }
.side .err { padding: .6rem .7rem; color: var(--k-danger); background: color-mix(in oklab, var(--k-danger) 10%, transparent); border-radius: var(--k-radius); white-space: pre-wrap; overflow-wrap: anywhere; }
.side .out { display: grid; gap: .5rem; }
.side .out .k { font-family: var(--k-mono, monospace); font-size: .8rem; }
${LOG_STYLE}
@media (max-width: 52rem) { .run-body, .run-body.closed { grid-template-columns: 1fr; grid-template-rows: minmax(16rem, 1fr) auto; } .run-main { border-right: 0; border-bottom: 1px solid var(--k-line); } .side { padding-left: 0; } }
`;

const TERMINAL = '<svg class="term" viewBox="0 0 16 16" aria-hidden="true"><rect x="1.5" y="2.5" width="13" height="11" rx="1.5"/><path d="M4.5 6.5L6.5 8l-2 1.5M8 10h3.5"/></svg>';

// ICONS draw a status in a 16px circle: a shape for each, so it does not
// rest on colour alone.
const ICONS = {
  ok: '<circle cx="8" cy="8" r="7.5" fill="currentColor"/><path d="M4.8 8.2l2.1 2.1 4.3-4.5" fill="none" stroke="#fff" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"/>',
  danger: '<circle cx="8" cy="8" r="7.5" fill="currentColor"/><path d="M5.6 5.6l4.8 4.8M10.4 5.6l-4.8 4.8" stroke="#fff" stroke-width="1.7" stroke-linecap="round"/>',
  warning: '<circle cx="8" cy="8" r="7.5" fill="currentColor"/><path d="M8 4.4v4.4" stroke="#fff" stroke-width="1.7" stroke-linecap="round"/><circle cx="8" cy="11.2" r="1" fill="#fff"/>',
  running: '<circle cx="8" cy="8" r="6.5" fill="none" stroke="currentColor" stroke-opacity=".25" stroke-width="2"/><path d="M8 1.5a6.5 6.5 0 0 1 6.5 6.5" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"/>',
  waiting: '<circle cx="8" cy="8" r="6.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-dasharray="2.6 2.4"/>',
  skipped: '<circle cx="8" cy="8" r="6.5" fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M4 12L12 4" stroke="currentColor" stroke-width="1.6"/>',
  idle: '<circle cx="8" cy="8" r="6.5" fill="none" stroke="currentColor" stroke-width="1.6"/>',
};

function icon(status) {
  const kind =
    { running: "running", queued: "waiting", waiting: "waiting", skipped: "skipped", not_started: "idle" }[status] ??
    (tone(status) === "muted" ? "idle" : tone(status));
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("class", "icon");
  svg.setAttribute("aria-hidden", "true");
  svg.innerHTML = ICONS[kind] ?? ICONS.idle;
  return svg;
}

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  return e;
}

// REF is an entity ref in full, kind:namespace/name.
const REF = /^[a-z0-9][a-z0-9.-]*:[a-z0-9][a-z0-9._-]*\/[^\s/,]+$/i;

// entityRef is ref as a link to its catalog page, in a <kigumi-entity-ref>,
// which previews the entity on hover and focus with what the user may read
// (the kit's, from ui-shell's picker.js); text that is no ref stays text.
// The link opens the page (k.navigate), leaving the dialog.
function entityRef(k, ref) {
  if (!REF.test(ref ?? "")) return document.createTextNode(ref ?? "");
  let href;
  try {
    href = k.entityPath(ref);
  } catch {
    return document.createTextNode(ref);
  }
  const a = el("a", ref, { href });
  a.addEventListener("click", (e) => {
    if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    k.navigate(href);
  });
  const box = el("kigumi-entity-ref", null, { ref });
  box.append(a);
  return box;
}

// refs is a value with each entity ref in it, comma-separated as a field
// of several holds them, an entityRef; null when not every part is one.
function refs(k, value) {
  const parts = String(value).split(",");
  if (!parts.every((p) => REF.test(p))) return null;
  const out = el("span");
  parts.forEach((p, i) => out.append(...(i ? [", "] : []), entityRef(k, p)));
  return out;
}

function date(s) {
  const d = s ? new Date(s) : null;
  return d && !Number.isNaN(d.getTime()) ? d : null;
}

// TICKS are the timeline's axis steps, in ms: the first that splits the run
// into at most five is used.
const S = 1000;
const TICKS = [100, 200, 500, S, 2 * S, 5 * S, 10 * S, 15 * S, 30 * S, 60 * S, 120 * S, 300 * S, 600 * S, 900 * S, 1800 * S, 3600 * S, 7200 * S, 21600 * S, 43200 * S, 86400 * S];

// tickLabel names an axis tick at ms into the run.
function tickLabel(ms) {
  if (ms === 0) return "0s";
  if (ms % S) return ms < S ? `${ms}ms` : `${ms / S}s`;
  return duration(new Date(0), new Date(ms));
}

function duration(start, end) {
  if (!start) return "";
  const ms = Math.max(0, (end ?? new Date()).getTime() - start.getTime());
  const secs = Math.round(ms / 1000);
  if (secs < 1) return `${ms}ms`;
  if (secs < 60) return `${secs}s`;
  if (secs < 3600) return `${Math.floor(secs / 60)}m ${secs % 60}s`;
  return `${Math.floor(secs / 3600)}h ${Math.floor((secs % 3600) / 60)}m`;
}

const tone = (status) => TONES[status] ?? "muted";
// label is the status in words: the engine's own when it has one.
const label = (status, own) => own || (status || "unknown").replaceAll("_", " ");

function badge(status, own) {
  const t = tone(status);
  return el("span", label(status, own), { class: `k-badge ${t === "muted" ? "" : `k-tone-${t}`}`.trim() });
}

// web says a link is a web address, as the plugin keeps it; never
// javascript: or the like.
const web = (href) => typeof href === "string" && /^https?:\/\//.test(href);

// layout places the steps of a graph, left to right: a step's column is
// the longest chain of steps it depends on. An edge that skips columns gets
// a waypoint in each column it crosses, which is ordered and given room like
// a small step, so the edge passes between steps rather than under them.
// Within a column, items start in the engine's order and move towards the middle
// of what they come from, to cross fewer edges.
function layout(steps) {
  const byId = new Map(steps.map((s) => [s.id, s]));
  const col = new Map();
  const visiting = new Set();
  const depth = (s) => {
    if (col.has(s.id)) return col.get(s.id);
    if (visiting.has(s.id)) return 0; // a cycle an engine would refuse; draw it anyway
    visiting.add(s.id);
    let d = 0;
    for (const p of s.depends) if (byId.has(p)) d = Math.max(d, depth(byId.get(p)) + 1);
    visiting.delete(s.id);
    col.set(s.id, d);
    return d;
  };
  steps.forEach(depth);

  // Items are steps and waypoints; each knows the items it comes from.
  const columns = [];
  const items = new Map();
  const add = (key, c, from, h) => {
    const it = { key, col: c, from, h };
    items.set(key, it);
    (columns[c] ??= []).push(it);
    return it;
  };
  for (const s of steps) add(s.id, col.get(s.id), [], NODE_H);
  const routes = []; // [from step, to step, waypoint keys]
  for (const s of steps) {
    const it = items.get(s.id);
    for (const p of s.depends) {
      if (!byId.has(p)) continue;
      let prev = p;
      const via = [];
      for (let c = col.get(p) + 1; c < col.get(s.id); c++) {
        const key = `\u0000${p}\u0000${s.id}\u0000${c}`;
        add(key, c, [prev], WAY_H);
        via.push(key);
        prev = key;
      }
      it.from.push(prev);
      routes.push([p, s.id, via]);
    }
  }

  const row = new Map();
  columns.forEach((c, i) => {
    if (i > 0) {
      const at = (it) => {
        const ps = it.from.filter((k) => row.has(k));
        return ps.length ? ps.reduce((a, k) => a + row.get(k), 0) / ps.length : Infinity;
      };
      c.sort((a, b) => at(a) - at(b));
    }
    c.forEach((it, j) => row.set(it.key, j));
  });

  const heightOf = (c) => c.reduce((a, it) => a + it.h, 0) + Math.max(0, c.length - 1) * GAP_Y;
  const tallest = Math.max(NODE_H, ...columns.map(heightOf));
  const pos = new Map();
  columns.forEach((c, i) => {
    let y = PAD + (tallest - heightOf(c)) / 2;
    for (const it of c) {
      pos.set(it.key, { x: PAD + i * (NODE_W + GAP_X), y, h: it.h });
      y += it.h + GAP_Y;
    }
  });
  return {
    pos,
    routes,
    width: PAD * 2 + columns.length * NODE_W + Math.max(0, columns.length - 1) * GAP_X,
    height: PAD * 2 + tallest,
  };
}

// edgePath draws an edge through points [x, y], with smooth bends between
// columns and straight runs across the columns it skips.
function edgePath(points) {
  let d = `M${points[0][0]},${points[0][1]}`;
  for (let i = 1; i < points.length; i++) {
    const [x1, y1] = points[i - 1];
    const [x2, y2] = points[i];
    if (y1 === y2) {
      d += ` L${x2},${y2}`;
      continue;
    }
    const dx = Math.max(16, (x2 - x1) / 2);
    d += ` C${x1 + dx},${y1} ${x2 - dx},${y2} ${x2},${y2}`;
  }
  return d;
}

class Run extends HTMLElement {
  #waitKey = "";
  #waits = [];
  #run = null;
  #selected = null; // a step's name, or "handler:<kind>"
  #hovered = null; // the same, for the node under the pointer
  #keyed = null; // and for the node the keyboard is on
  #redrawing = false;
  #view = "graph";
  #timer = 0;
  #clock = 0;
  #outputs = new Map(); // step name -> outputs answer
  #parts = null;
  #resize = null;
  #zoom = 0; // the graph's scale; 0 fits it to the pane
  #open = false; // whether the details pane is shown: at first not
  #logs = null; // the LogView, for users who may read logs
  #off = null; // stops hearing live events

  connectedCallback() {
    if (!this.kigumi || this.#parts) return;
    const style = el("style");
    style.textContent = STYLE;
    this.replaceChildren(style, el("p", "Loading…", { class: "k-muted" }));
    this.#load().catch((err) => this.replaceChildren(style, el("p", `Cannot show this run: ${err.message}`, { class: "k-error" })));
  }

  disconnectedCallback() {
    this.#logs?.stop();
    this.#off?.();
    this.#off = null;
    clearTimeout(this.#timer);
    clearInterval(this.#clock);
    this.#resize?.disconnect();
    this.#resize = null;
  }

  get #data() {
    return this.kigumi.dialog?.data ?? {};
  }

  // fail makes the error of an answer that is not a success, with its
  // status.
  async #fail(r) {
    const err = new Error((await r.json().catch(() => ({})))?.error?.message ?? `HTTP ${r.status}`);
    err.status = r.status;
    return err;
  }

  async #get(path, params) {
    const r = await this.#ask(path, params, "application/json");
    if (!r.ok) throw await this.#fail(r);
    return r.json();
  }

  async #text(path, params) {
    const r = await this.#ask(path, params, "text/plain");
    if (!r.ok) throw await this.#fail(r);
    return r.text();
  }

  // ask is a call on this run: path is what follows the run's address.
  #ask(path, params, accept) {
    const k = this.kigumi;
    const q = new URLSearchParams({ entity: k.entityRef, ...params });
    const { engine, id } = this.#data;
    return k.fetch(`/runs/${encodeURIComponent(engine)}/${encodeURIComponent(id)}${path}?${q}`, { headers: { Accept: accept } });
  }

  // read gets the run, with the parts an engine may leave out given empty.
  async #read() {
    const r = await this.#get("");
    r.steps = (r.steps ?? []).map((s) => ({ ...s, depends: s.depends ?? [] }));
    r.handlers = (r.handlers ?? []).map((s) => ({ ...s, depends: s.depends ?? [] }));
    r.labels ??= {};
    r.params ??= {};
    r.outputs ??= {};
    return r;
  }

  async #load() {
    this.#run = await this.#read();
    this.#build();
    this.#schedule();
    // An engine says a run of the entity changed: if it may be this one,
    // still going, ask now rather than at the next poll, which follows
    // its steps and logs.
    this.#off = this.kigumi.events?.on?.("*", (e) => {
      if (!e.relist && !/\.run\.changed\.v1$/.test(e.type)) return;
      if (ACTIVE.has(this.#run.status)) this.#refreshNow();
    }) ?? null;
  }

  // schedule asks again while the run is not over.
  #schedule() {
    clearTimeout(this.#timer);
    const r = this.#run;
    const secs = r.refresh?.running || r.refresh?.idle;
    if (!ACTIVE.has(r.status) || !secs) return;
    this.#timer = setTimeout(() => this.#refreshNow(), secs * 1000);
  }

  async #refreshNow() {
    clearTimeout(this.#timer);
    try {
      const was = this.#run.status;
      this.#run = await this.#read();
      if (was !== this.#run.status || ACTIVE.has(this.#run.status)) this.#outputs.clear();
      this.#render();
      this.#logs?.refresh();
    } catch (err) {
      console.warn(`${RUN}: refresh failed:`, err);
    }
    this.#schedule();
  }

  // build makes the parts that stay: the header, tools and panes.
  #build() {
    const style = this.querySelector("style");
    const head = el("header", null, { class: "run-head" });
    const error = el("div");
    const tools = el("div", null, { class: "run-tools" });
    const seg = el("div", null, { class: "seg", role: "group", "aria-label": "View" });
    const views = [["graph", "Graph"], ["timeline", "Timeline"]];
    if (this.#run.logs?.run || this.#run.logs?.steps) views.push(["logs", "Logs"]);
    for (const [v, t] of views) {
      const b = el("button", t, { type: "button", "aria-pressed": String(this.#view === v), "data-view": v });
      b.addEventListener("click", () => this.#setView(v));
      seg.append(b);
    }
    const legend = el("span", "Click a step for its details", { class: "legend" });
    const toggle = el("button", null, { type: "button", class: "toggle", "aria-controls": "run-side", title: "Show or hide the details" });
    toggle.innerHTML = '<svg viewBox="0 0 16 16" aria-hidden="true"><rect x="1.5" y="2.5" width="13" height="11" rx="1.5"/><path d="M10 2.5v11"/></svg>';
    toggle.append("Details");
    toggle.addEventListener("click", () => this.#showSide(!this.#open));
    tools.append(seg, legend, toggle);
    if (this.#run.logs?.run || this.#run.logs?.steps) {
      this.#logs = new LogView({
        get: (path, params) => this.#get(path, params),
        text: (path, params) => this.#text(path, params),
        run: () => this.#run,
        logs: () => this.#run.logs ?? { run: false, steps: false },
        entries: () => [...this.#run.steps.map((s) => [s.id, s, s.name]), ...this.#run.handlers.map((s) => [`handler:${s.id}`, s, s.name])],
        icon,
        label,
        tone,
        duration,
        active: (status) => ACTIVE.has(status),
        pick: (key) => this.#select(key),
        fileName: `${this.#data.engine}-${this.#data.id}`.replace(/[^A-Za-z0-9._-]+/g, "_"),
      });
    }
    const canvas = el("div", null, { class: "run-canvas", tabindex: "0", "aria-label": "Steps" });
    canvas.addEventListener("click", (e) => {
      if (e.target === canvas || e.target.classList?.contains("graph")) this.#select(null);
    });
    canvas.addEventListener("keydown", (e) => this.#key(e));
    // What the pointer or keyboard is on is lit, else what is selected. Both
    // are kept across a redraw, which replaces the nodes.
    canvas.addEventListener("pointerover", (e) => {
      if (canvas.classList.contains("panning")) return;
      this.#hovered = e.target.closest?.(".node")?.dataset.key ?? null;
      this.#light();
    });
    canvas.addEventListener("pointerleave", () => {
      this.#hovered = null;
      this.#light();
    });
    canvas.addEventListener("focusin", (e) => {
      this.#keyed = e.target.matches(".node:focus-visible") ? e.target.dataset.key : null;
      this.#light();
    });
    canvas.addEventListener("focusout", () => {
      if (this.#redrawing) return;
      this.#keyed = null;
      this.#light();
    });
    canvas.addEventListener("wheel", (e) => this.#wheel(e), { passive: false });
    this.#pannable(canvas);
    const zoom = el("div", null, { class: "zoom", role: "group", "aria-label": "Zoom" });
    const level = el("button", null, { type: "button", class: "level", title: "Actual size" });
    const zbtn = (text, title, f) => {
      const b = el("button", text, { type: "button", title, "aria-label": title });
      b.addEventListener("click", f);
      return b;
    };
    const fit = zbtn("Fit", "Fit to the pane", () => this.#setZoom(0));
    level.addEventListener("click", () => this.#setZoom(1));
    const out = zbtn("−", "Zoom out", () => this.#zoomBy(-1));
    const into = zbtn("+", "Zoom in", () => this.#zoomBy(1));
    zoom.append(out, level, into, fit);
    const stage = el("div", null, { class: "stage" });
    stage.append(canvas, zoom);
    const side = el("aside", null, { class: "side", id: "run-side", "aria-live": "polite" });
    const main = el("section", null, { class: "run-main" });
    main.append(tools, stage);
    if (this.#logs) main.append(this.#logs.element);
    const body = el("div", null, { class: "run-body" });
    body.append(main, side);
    const root = el("div", null, { class: "run" });
    root.append(head, error, body);
    // Escape anywhere in the run first lets go of the step picked.
    root.addEventListener("keydown", (e) => {
      if (e.key !== "Escape" || e.defaultPrevented || !this.#selected) return;
      e.preventDefault();
      this.#select(null);
    });
    this.replaceChildren(style, root);
    this.#parts = { head, error, canvas, side, body, toggle, zoom, level, fit, out, into, seg, legend, stage };
    this.#showSide(this.#open);
    this.#render();
    this.#clock = setInterval(() => this.#tickClock(), 1000);
  }

  #render() {
    this.#renderHead();
    this.#renderMain();
    this.#renderSide();
  }

  #renderHead() {
    const r = this.#run;
    const { head, error } = this.#parts;
    const start = date(r.startedAt);
    const end = date(r.finishedAt);
    const facts = el("div", null, { class: "facts" });
    const fact = (name, value, attrs) => {
      const s = el("span", `${name} `, attrs);
      const b = el("b");
      b.append(...[value].flat());
      s.append(b);
      facts.append(s);
    };
    if (start) fact("Started", format(start), { title: start.toISOString() });
    if (start) fact("Duration", duration(start, end), { "data-clock": end ? null : "run" });
    if (r.startedBy) fact("Started by", entityRef(this.kigumi, r.startedBy));
    if (r.trigger) fact("Trigger", r.trigger);
    // The latest decided approval; the details list them all.
    const decided = (r.approvals ?? []).at(-1);
    if (decided) fact(decided.decision === "approved" ? "Approved" : "Rejected", `${decided.title || decided.step}, ${format(date(decided.at))}`);
    const id = el("span", null, { class: "k-muted" });
    id.append("Run ", el("code", r.id));
    const title = el("b", r.title);
    const engine = el("span", r.engineTitle ?? r.engine, { class: "k-badge", title: "The engine the run is on" });
    const open = web(r.href) ? el("a", `Open in ${r.engineTitle ?? r.engine} ↗`, { href: r.href, target: "_blank", rel: "noopener" }) : null;
    head.replaceChildren(badge(r.status, r.statusLabel), title, engine, id, facts, el("span", null, { class: "spacer" }), ...(open ? [open] : []));
    // The waits are drawn again only when they change, so what someone
    // types into one survives the refreshes.
    const waitKey = JSON.stringify((r.waits ?? []).map((w) => [w.step, w.since, w.canDecide]));
    if (waitKey !== this.#waitKey) {
      this.#waitKey = waitKey;
      this.#waits = (r.waits ?? []).map((w) => waitPanel(this.kigumi, r, w, () => this.#refreshNow()));
    }
    error.replaceChildren(...(r.error ? [el("div", r.error, { class: "k-banner k-tone-danger run-error" })] : []), ...this.#waits);
  }

  // tickClock keeps running durations current between refreshes.
  #tickClock() {
    if (!this.#run || !ACTIVE.has(this.#run.status)) return;
    for (const n of this.querySelectorAll("[data-clock]")) {
      const name = n.dataset.clock;
      const s = name === "run" ? this.#run : this.#step(name);
      const text = duration(date(s?.startedAt), date(s?.finishedAt));
      const target = n.querySelector("b") ?? n;
      if (target.textContent !== text) target.textContent = text;
    }
  }

  // waitsAt says the run waits at step s for a person.
  #waitsAt(s) {
    return s.status === "waiting" || (this.#run.waits ?? []).some((w) => w.step === s.id);
  }

  // step is the step a key names: a step's id, or handler: and a handler's.
  #step(key) {
    if (key?.startsWith("handler:")) return this.#run.handlers.find((s) => s.id === key.slice(8));
    return this.#run.steps.find((s) => s.id === key);
  }

  // setView shows the graph, the timeline or the logs.
  #setView(v) {
    this.#view = v;
    const { seg, legend, stage } = this.#parts;
    for (const x of seg.children) x.setAttribute("aria-pressed", String(x.dataset.view === v));
    legend.hidden = stage.hidden = v === "logs";
    if (v === "logs") this.#logs.setSource(this.#selected ?? (this.#logs.source === "run" ? "run" : "all"));
    this.#logs?.show(v === "logs");
    if (v !== "logs") this.#renderMain();
  }

  // showLogs shows the logs of step key (null: all).
  #showLogs(key) {
    this.#logs.setSource(key ?? "all");
    this.#setView("logs");
  }

  #renderMain() {
    if (this.#view === "logs") return;
    const { canvas } = this.#parts;
    const keep = [canvas.scrollLeft, canvas.scrollTop];
    // Redrawing drops the focused step; it is given back, so the keys keep
    // working and Escape does not reach the dialog.
    const focused = canvas.contains(document.activeElement);
    // Lit before it is in the page: lit after, every node would fade to where
    // it already was.
    const view = this.#view === "graph" ? this.#graph() : this.#timeline();
    this.#light(view);
    this.#redrawing = true;
    canvas.replaceChildren(view);
    this.#redrawing = false;
    this.#fit();
    [canvas.scrollLeft, canvas.scrollTop] = keep;
    if (focused) {
      const key = this.#keyed ?? this.#selected;
      const n = [...canvas.querySelectorAll("[data-key]")].find((b) => b.dataset.key === key);
      (n ?? canvas).focus({ preventScroll: true });
    }
  }

  // light marks a step, its edges and the steps at their other ends, and dims
  // the rest. A handler has no edges, so nothing dims for one.
  #light(wrap = this.#parts.canvas.querySelector(".fit")) {
    const graph = wrap?.querySelector(".graph");
    if (!graph) return;
    const key = this.#hovered ?? this.#keyed ?? this.#selected;
    const nodes = [...graph.querySelectorAll(".node")];
    const on = new Set(nodes.some((n) => n.dataset.key === key) ? [key] : []);
    for (const e of graph.querySelectorAll(".edge")) {
      const { from, to } = e.dataset;
      const lit = on.has(key) && (from === key || to === key);
      e.classList.toggle("lit", lit);
      if (lit) on.add(from).add(to);
    }
    wrap.classList.toggle("focus", on.size > 0);
    for (const n of wrap.querySelectorAll(".node")) n.classList.toggle("on", on.has(n.dataset.key));
  }

  // fit scales the graph: to #zoom, or, at 0, down to fit the pane (never
  // up). It is kept as the pane is resized.
  #fit() {
    const { canvas, zoom, level, fit, out, into } = this.#parts;
    const g = canvas.querySelector(".fit");
    zoom.hidden = !g?.querySelector(".graph");
    if (!g) return;
    let z = this.#zoom;
    if (!z) {
      g.style.zoom = "";
      const room = [canvas.clientWidth - 8, canvas.clientHeight - 8];
      z = Math.max(ZOOM_MIN, Math.min(1, room[0] / g.scrollWidth, room[1] / g.scrollHeight));
    }
    g.style.zoom = String(z);
    // A button that would change nothing is off.
    level.textContent = `${Math.round(z * 100)}%`;
    level.disabled = z === 1;
    fit.disabled = !this.#zoom;
    out.disabled = z <= ZOOM_MIN;
    into.disabled = z >= ZOOM_MAX;
    if (!this.#resize) {
      this.#resize = new ResizeObserver(() => {
        if (!this.#zoom) this.#fit();
      });
      this.#resize.observe(canvas);
    }
  }

  // setZoom scales the graph to z (0: fit), keeping the point at x, y of
  // the pane where it is: the pane's middle unless given.
  #setZoom(z, x, y) {
    const { canvas } = this.#parts;
    const g = canvas.querySelector(".fit");
    const was = Number(g?.style.zoom) || 1;
    x ??= canvas.clientWidth / 2;
    y ??= canvas.clientHeight / 2;
    const at = [(canvas.scrollLeft + x) / was, (canvas.scrollTop + y) / was];
    this.#zoom = z && Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, Math.round(z * 100) / 100));
    this.#fit();
    const now = Number(g?.style.zoom) || 1;
    canvas.scrollLeft = at[0] * now - x;
    canvas.scrollTop = at[1] * now - y;
  }

  // zoomBy zooms in (1) or out (-1) by one notch from the scale shown.
  #zoomBy(dir, x, y) {
    const g = this.#parts.canvas.querySelector(".fit");
    const z = Number(g?.style.zoom) || 1;
    this.#setZoom(z * ZOOM_STEP ** dir, x, y);
  }

  // wheel zooms with Ctrl (or a pinch, which browsers send so) around the
  // pointer; a plain wheel scrolls.
  #wheel(e) {
    if (!e.ctrlKey || this.#view !== "graph") return;
    e.preventDefault();
    const r = this.#parts.canvas.getBoundingClientRect();
    this.#zoomBy(e.deltaY < 0 ? 1 : -1, e.clientX - r.left, e.clientY - r.top);
  }

  // pannable lets the pane be dragged by its background. A drag is not a
  // click, so it keeps the step picked.
  #pannable(canvas) {
    let drag = null;
    canvas.addEventListener("pointerdown", (e) => {
      if (e.button !== 0 || e.target.closest("button")) return;
      drag = { x: e.clientX, y: e.clientY, left: canvas.scrollLeft, top: canvas.scrollTop, moved: false };
    });
    canvas.addEventListener("pointermove", (e) => {
      if (!drag) return;
      const dx = e.clientX - drag.x;
      const dy = e.clientY - drag.y;
      if (!drag.moved && Math.hypot(dx, dy) < 4) return;
      if (!drag.moved) {
        drag.moved = true;
        canvas.setPointerCapture(e.pointerId);
        canvas.classList.add("panning");
      }
      canvas.scrollLeft = drag.left - dx;
      canvas.scrollTop = drag.top - dy;
    });
    const end = (e) => {
      if (drag?.moved) {
        canvas.classList.remove("panning");
        // The click that ends a drag does not let go of the step.
        canvas.addEventListener("click", (c) => c.stopImmediatePropagation(), { capture: true, once: true });
      }
      drag = null;
    };
    canvas.addEventListener("pointerup", end);
    canvas.addEventListener("pointercancel", end);
  }

  #node(s, key, extra = "") {
    const start = date(s.startedAt);
    const end = date(s.finishedAt);
    const active = ACTIVE.has(s.status);
    const b = el("button", null, {
      type: "button",
      class: `node t-${tone(s.status)}${s.status === "running" ? " spin" : ""}${this.#waitsAt(s) ? " waits" : ""}${s.status === "skipped" || s.status === "not_started" ? " faded" : ""} ${extra}`.trim(),
      "aria-pressed": String(this.#selected === key),
      "data-key": key,
    });
    // The icon says how the step went (its name in the tooltip), the end
    // how long it took, the line below what it does. The clock keeps a running
    // step's time current.
    b.title = `${s.name}: ${label(s.status, s.statusLabel)}${s.description ? ` · ${s.description}` : ""}`;
    const time = el("span", start ? duration(start, end) : "", { class: "time", "data-clock": active && start ? key : null });
    const line = el("span", null, { class: "line" });
    line.append(el("span", s.name, { class: "name" }), el("span", label(s.status, s.statusLabel), { class: "sr" }), time);
    const text = el("span", null, { class: "text" });
    text.append(line);
    if (s.description) text.append(el("span", s.description, { class: "desc" }));
    b.append(icon(s.status), text);
    b.addEventListener("click", (e) => {
      e.stopPropagation();
      this.#select(this.#selected === key ? null : key);
    });
    return b;
  }

  #graph() {
    const steps = this.#run.steps;
    const wrap = el("div", null, { class: "fit" });
    if (!steps.length) {
      wrap.append(el("p", "This run has no steps.", { class: "k-muted" }));
      return wrap;
    }
    const { pos, routes, width, height } = layout(steps);
    const g = el("div", null, { class: "graph" });
    g.style.width = `${width}px`;
    g.style.height = `${height}px`;
    const NS = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(NS, "svg");
    svg.setAttribute("width", String(width));
    svg.setAttribute("height", String(height));
    for (const [p, name, via] of routes) {
      const from = pos.get(p);
      const to = pos.get(name);
      // Out of the step's right side, across each waypoint's column, into
      // the next step's left side.
      const points = [[from.x + NODE_W, from.y + NODE_H / 2]];
      for (const k of via) {
        const w = pos.get(k);
        points.push([w.x, w.y + w.h / 2], [w.x + NODE_W, w.y + w.h / 2]);
      }
      points.push([to.x, to.y + NODE_H / 2]);
      const path = document.createElementNS(NS, "path");
      path.setAttribute("d", edgePath(points));
      const parent = this.#step(p);
      path.setAttribute("class", `edge${parent?.status === "succeeded" ? " done" : ""}`);
      path.dataset.from = p;
      path.dataset.to = name;
      svg.append(path);
    }
    g.append(svg);
    for (const s of steps) {
      const n = this.#node(s, s.id);
      const p = pos.get(s.id);
      n.style.left = `${p.x}px`;
      n.style.top = `${p.y}px`;
      g.append(n);
    }
    wrap.append(g);
    const handlers = this.#run.handlers;
    if (handlers.length) {
      const h = el("div", null, { class: "handlers" });
      h.append("Handlers");
      for (const s of handlers) h.append(this.#node(s, `handler:${s.id}`));
      wrap.append(h);
    }
    return wrap;
  }

  #timeline() {
    const all = [...this.#run.steps.map((s) => [s.id, s, s.name]), ...this.#run.handlers.map((s) => [`handler:${s.id}`, s, s.name])];
    const times = all.flatMap(([, s]) => [date(s.startedAt), date(s.finishedAt)]).filter(Boolean);
    const t = el("div", null, { class: "timeline" });
    if (!times.length) {
      t.append(el("p", "No step has started yet.", { class: "k-muted" }));
      return t;
    }
    const t0 = Math.min(...times.map((d) => d.getTime()));
    const t1 = Math.max(Date.now() * (ACTIVE.has(this.#run.status) ? 1 : 0), ...times.map((d) => d.getTime()));
    const span = Math.max(1, t1 - t0);
    const axis = el("div", null, { class: "axis" });
    const every = TICKS.find((ms) => span / ms <= 5) ?? span;
    for (let at = 0; at <= span; at += every) {
      const tick = el("span", tickLabel(at));
      tick.style.left = `${(at / span) * 100}%`;
      axis.append(tick);
    }
    t.append(el("span"), axis);
    for (const [key, s, name] of all) {
      const b = el("button", name, { type: "button", class: "label", "data-key": key, "aria-pressed": String(this.#selected === key), title: s.description || name });
      const lane = el("div", null, { class: `lane t-${tone(s.status)}`, title: `${name}: ${label(s.status, s.statusLabel)}` });
      const start = date(s.startedAt);
      if (start) {
        const end = date(s.finishedAt) ?? new Date(Math.max(Date.now(), start.getTime()));
        const bar = el("div", null, { class: `bar${ACTIVE.has(s.status) ? " active" : ""}` });
        bar.style.left = `${((start.getTime() - t0) / span) * 100}%`;
        bar.style.width = `${(Math.max(0, end.getTime() - start.getTime()) / span) * 100}%`;
        lane.append(bar);
      }
      const pick = () => this.#select(this.#selected === key ? null : key);
      b.addEventListener("click", pick);
      lane.addEventListener("click", pick);
      t.append(b, lane);
    }
    return t;
  }

  #select(key) {
    this.#selected = key;
    // Picking a step shows its details, and its logs when they show.
    if (key && !this.#open) this.#showSide(true);
    if (this.#view === "logs" && (key || this.#logs.source !== "run")) this.#logs.setSource(key ?? "all");
    this.#renderMain();
    this.#renderSide();
  }

  // showSide shows or hides the details pane; the graph refits to the room.
  #showSide(open) {
    this.#open = open;
    this.#parts.body.classList.toggle("closed", !open);
    this.#parts.toggle.setAttribute("aria-expanded", String(open));
  }

  // key moves the selection with the arrow keys, in the engine's step order.
  #key(e) {
    if (!["ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight"].includes(e.key)) return;
    const keys = [...this.#run.steps.map((s) => s.id), ...this.#run.handlers.map((s) => `handler:${s.id}`)];
    if (!keys.length) return;
    e.preventDefault();
    const i = keys.indexOf(this.#selected);
    const next = e.key === "ArrowDown" || e.key === "ArrowRight" ? i + 1 : i < 0 ? keys.length - 1 : i - 1;
    this.#select(keys[(next + keys.length) % keys.length]);
  }

  #renderSide() {
    const { side } = this.#parts;
    const s = this.#selected ? this.#step(this.#selected) : null;
    if (!s) {
      this.#selected = null;
      side.replaceChildren(...this.#runDetails());
    } else {
      side.replaceChildren(...this.#stepDetails(s));
    }
  }

  #facts(rows) {
    const dl = el("dl");
    for (const [k, v, attrs] of rows) {
      if (v == null || v === "") continue;
      const dd = el("dd", null, attrs);
      dd.append(...[v].flat());
      dl.append(el("dt", k), dd);
    }
    return dl;
  }

  #runDetails() {
    const r = this.#run;
    const start = date(r.startedAt);
    const end = date(r.finishedAt);
    const out = [el("h3", "Run"), el("p", "Pick a step for what it ran and produced.", { class: "k-muted" })];
    const counts = {};
    for (const s of r.steps) counts[s.status] = (counts[s.status] ?? 0) + 1;
    out.push(
      this.#facts([
        ["Status", badge(r.status, r.statusLabel)],
        ["Workflow", r.workflow && entityRef(this.kigumi, r.workflow)],
        ["Steps", Object.entries(counts).map(([st, n]) => `${n} ${label(st)}`).join(", ")],
        ["Queued", format(date(r.queuedAt))],
        ["Started", format(start)],
        ["Finished", format(end)],
        ["Duration", duration(start, end), { "data-clock": start && !end ? "run" : null }],
        ["Started by", r.startedBy && entityRef(this.kigumi, r.startedBy)],
        ["Trigger", r.trigger],
      ]),
    );
    // Decided approvals, as the engine records them. Who decided is in the
    // audit trail: the engine has only the plugin that called it.
    if (r.approvals?.length) {
      out.push(el("h4", "Approvals"), this.#pairs(r.approvals.map((a) => [a.title || a.step, [
        `${a.decision === "approved" ? "Approved" : "Rejected"} ${format(date(a.at))}`,
        ...Object.entries(a.inputs ?? {}).sort(([x], [y]) => x.localeCompare(y)).map(([k, v]) => `, ${k}: ${v}`),
        ...(a.reason ? [`: ${a.reason}`] : []),
      ].join("")])), el("p", "Who approved or rejected each is in the audit trail.", { class: "k-muted" }));
    }
    const params = Object.entries(r.params).sort(([a], [b]) => a.localeCompare(b));
    if (params.length) out.push(el("h4", "Parameters"), this.#pairs(params));
    const labels = Object.entries(r.labels).sort(([a], [b]) => a.localeCompare(b));
    if (labels.length) {
      const chips = el("div", null, { class: "chips" });
      for (const [k, v] of labels) chips.append(el("code", `${k}=${v}`));
      out.push(el("h4", "Labels"), chips);
    }
    const outputs = Object.entries(r.outputs);
    if (outputs.length) {
      const box = el("div", null, { class: "out" });
      for (const [k, v] of outputs.sort(([a], [b]) => a.localeCompare(b))) box.append(el("span", k, { class: "k" }), el("pre", v));
      out.push(el("h4", "Outputs"), box);
    }
    return out;
  }

  // pairs shows name and value pairs, a long value in a block of its own
  // and entity refs as entityRefs.
  #pairs(entries) {
    const box = el("div", null, { class: "out" });
    for (const [k, v] of entries) box.append(el("span", k, { class: "k" }), refs(this.kigumi, v) ?? el("pre", v));
    return box;
  }

  #stepDetails(s) {
    const key = this.#selected;
    const start = date(s.startedAt);
    const end = date(s.finishedAt);
    const back = el("button", "← Run", { type: "button", class: "back" });
    back.addEventListener("click", () => this.#select(null));
    const title = el("h3", s.name);
    title.append(badge(s.status, s.statusLabel));
    const row = el("div", null, { class: "title-row" });
    row.append(title);
    if (this.#logs && this.#run.logs?.steps) {
      const logs = el("button", null, { type: "button", class: "logs-link", title: `The logs of ${s.name}` });
      logs.innerHTML = TERMINAL;
      logs.append("Logs");
      logs.addEventListener("click", () => this.#showLogs(key));
      row.append(logs);
    }
    const out = [back, row];
    if (s.description) out.push(el("p", s.description, { class: "k-muted" }));
    const chips = (ids) => {
      const box = el("div", null, { class: "chips" });
      for (const id of ids) {
        const to = this.#step(id);
        const c = el("button", to?.name ?? id, { type: "button", class: "chip", title: `Show ${to?.name ?? id}` });
        c.addEventListener("click", () => this.#select(id));
        box.append(c);
      }
      return box;
    };
    const after = s.depends.filter((d) => this.#step(d));
    const next = key.startsWith("handler:") ? [] : this.#run.steps.filter((x) => x.depends.includes(s.id)).map((x) => x.id);
    const text = (s.detail ?? []).filter((d) => d.format !== "code");
    out.push(
      this.#facts([
        ["Started", format(start)],
        ["Finished", format(end)],
        ["Duration", start ? duration(start, end) : "", { "data-clock": start && !end ? key : null }],
        ["Retries", s.retryCount ? String(s.retryCount) : ""],
        ...text.map((d) => [d.label, d.value]),
        ["After", after.length ? chips(after) : null],
        ["Before", next.length ? chips(next) : null],
      ]),
    );
    if (s.error) out.push(el("h4", "Error"), el("div", s.error, { class: "err" }));
    // What the engine gives as code is shown as it is.
    for (const d of (s.detail ?? []).filter((d) => d.format === "code")) out.push(el("h4", d.label), el("pre", d.value));
    if (s.children?.length) {
      out.push(el("h4", "Started runs"), this.#facts(s.children.map((id, i) => [`Run ${i + 1}`, el("code", id)])));
    }
    out.push(el("h4", "Outputs"), this.#stepOutputs(s));
    return out;
  }

  // stepOutputs shows the values the step published, asked for when it is
  // first picked.
  #stepOutputs(s) {
    const box = el("div", null, { class: "out" });
    if (!s.outputs) {
      box.append(el("p", s.startedAt && !ACTIVE.has(s.status) ? "This step published none." : "None yet.", { class: "k-muted" }));
      return box;
    }
    if (!s.startedAt || ACTIVE.has(s.status)) {
      box.append(el("p", "It publishes outputs when it is done.", { class: "k-muted" }));
      return box;
    }
    const show = (ans) => {
      const outputs = Object.entries(ans.outputs ?? {}).sort(([a], [b]) => a.localeCompare(b));
      if (!outputs.length) {
        box.replaceChildren(el("p", "This step published none.", { class: "k-muted" }));
        return;
      }
      box.replaceChildren();
      for (const [k, v] of outputs) box.append(el("span", k, { class: "k" }), el("pre", v));
    };
    const cached = this.#outputs.get(s.id);
    if (cached) {
      show(cached);
      return box;
    }
    box.append(el("p", "Loading…", { class: "k-muted" }));
    if (this.#selected?.startsWith("handler:")) {
      box.replaceChildren(el("p", "Handlers publish none here.", { class: "k-muted" }));
      return box;
    }
    this.#get(`/steps/${encodeURIComponent(s.id)}/outputs`)
      .then((ans) => {
        this.#outputs.set(s.id, ans);
        show(ans);
      })
      .catch((err) => box.replaceChildren(el("p", `Cannot read outputs: ${err.message}`, { class: "k-muted" })));
    return box;
  }
}

if (!customElements.get(RUN)) customElements.define(RUN, Run);
