
// The logs of a run, in the run's dialog: the run's own log, or the stdout
// and stderr of one step or of all of them, as its engine keeps them (two
// logs a step, so their lines cannot be put back in the order they were
// written). The last page of a log is read first, and earlier ones when
// asked; logs of steps still running are asked for again, from the line after
// the last one read. The run's element gives what it knows through a host:
// see LogView.

// Counts, grouped as the viewer reads numbers.
const num = new Intl.NumberFormat();
const POLL = 1500; // ms between asks while a step shown runs
const PAGE = 1000; // the most lines one answer holds (workflow.v1's)
const RUN_LOG = "\u0000run";

export const LOG_STYLE = `
.logs { display: grid; grid-template-rows: auto 1fr auto; min-height: 0; border: 1px solid var(--k-line); border-radius: var(--k-radius); overflow: hidden; background: var(--k-surface, var(--k-bg)); }
.logs[hidden] { display: none; }
.logs-bar { display: flex; flex-wrap: wrap; align-items: center; gap: .5rem; padding: .5rem .6rem; border-bottom: 1px solid var(--k-line); background: light-dark(color-mix(in oklab, var(--k-fg) 2.5%, var(--k-surface, var(--k-bg))), color-mix(in oklab, var(--k-fg) 4%, var(--k-surface, var(--k-bg)))); }
.logs-bar select { width: auto; max-width: 16rem; margin: 0; padding: .25rem 1.8rem .25rem .5rem; font-size: .85rem; }
.logs-bar .grow { flex: 1; }
.logs-bar .seg { display: inline-flex; border: 1px solid var(--k-line); border-radius: var(--k-radius); overflow: hidden; }
.logs-bar .seg button { margin: 0; padding: .25rem .6rem; border: 0; border-radius: 0; background: none; color: var(--k-muted); font: inherit; font-size: .8rem; cursor: pointer; filter: none; }
.logs-bar .seg button[aria-pressed="true"] { background: var(--k-soft); color: var(--k-fg); }
.logs-state { display: inline-flex; align-items: center; gap: .4rem; color: var(--k-muted); font-size: .8rem; white-space: nowrap; }
.logs-state .icon { width: 14px; height: 14px; color: var(--tone); }
.logs-state.spin .icon { animation: spin 1s linear infinite; }
.live { display: inline-flex; align-items: center; gap: .35rem; padding: .1rem .5rem; color: var(--k-info); font-size: .72rem; font-weight: 600; letter-spacing: .04em; text-transform: uppercase; background: color-mix(in oklab, var(--k-info) 12%, transparent); border-radius: 999px; }
.live::before { content: ""; width: 7px; height: 7px; background: var(--k-info); border-radius: 50%; animation: pulse 1.4s ease-in-out infinite; }
@keyframes pulse { 0%, 100% { opacity: 1; transform: scale(1); } 50% { opacity: .35; transform: scale(.7); } }
.find { display: inline-flex; align-items: center; gap: .15rem; padding: 0 .25rem 0 .5rem; border: 1px solid var(--k-line); border-radius: var(--k-radius); background: var(--k-surface, var(--k-bg)); }
.find:focus-within { border-color: var(--k-primary); box-shadow: 0 0 0 3px color-mix(in oklab, var(--k-primary) 20%, transparent); }
.find > svg { flex: none; width: 14px; height: 14px; color: var(--k-muted); fill: none; stroke: currentColor; stroke-width: 1.6; stroke-linecap: round; }
.find input { width: 12rem; margin: 0; padding: .25rem .2rem; font-size: .85rem; background: none; border: 0; box-shadow: none; outline: none; }
.find input:focus-visible { box-shadow: none; }
.find input::-webkit-search-cancel-button { cursor: pointer; }
.find input.bad { color: var(--k-danger); }
.find .count { min-width: 4.5rem; color: var(--k-muted); font-size: .75rem; text-align: right; font-variant-numeric: tabular-nums; white-space: nowrap; }
.ib { display: inline-flex; align-items: center; justify-content: center; gap: .3rem; min-width: 1.75rem; height: 1.75rem; margin: 0; padding: 0 .35rem; font: inherit; font-size: .78rem; color: var(--k-muted); background: none; border: 0; border-radius: calc(var(--k-radius) - 2px); cursor: pointer; filter: none; }
.ib:hover:enabled { color: var(--k-fg); background: var(--k-soft); }
.ib[aria-pressed="true"] { color: var(--k-primary); background: color-mix(in oklab, var(--k-primary) 12%, transparent); }
.ib:disabled { opacity: .45; cursor: default; }
.ib svg { width: 15px; height: 15px; fill: none; stroke: currentColor; stroke-width: 1.6; stroke-linecap: round; stroke-linejoin: round; }
.ib .mono { font-family: var(--k-mono, monospace); font-size: .75rem; font-weight: 600; }
.tools { display: inline-flex; align-items: center; gap: .1rem; }
.logs-scroll { --bg: light-dark(var(--k-surface, var(--k-bg)), color-mix(in oklab, black 25%, var(--k-surface, var(--k-bg)))); position: relative; overflow: auto; min-height: 0; font: .8rem/1.55 var(--k-mono, monospace); tab-size: 4; background: var(--bg); }
.logs-scroll:focus-visible { outline: 2px solid var(--k-primary); outline-offset: -2px; }
.lines { min-width: max-content; padding: .25rem 0 .75rem; }
.logs.wrap .lines { min-width: 0; }
.ln { display: flex; padding-right: 1rem; }
.ln:hover { background: color-mix(in oklab, var(--k-fg) 5%, transparent); }
.ln .no { position: sticky; left: 0; flex: none; box-sizing: border-box; width: var(--gutter, 4ch); padding: 0 .9rem 0 .5rem; color: color-mix(in oklab, var(--k-muted) 75%, transparent); text-align: right; user-select: none; background: var(--bg); border-right: 1px solid var(--k-line); }
.ln .tx { padding-left: .8rem; white-space: pre; }
.logs.wrap .ln .tx { white-space: pre-wrap; overflow-wrap: anywhere; }
.ln.err { box-shadow: inset 3px 0 var(--k-danger); background: color-mix(in oklab, var(--k-danger) 6%, transparent); }
.ln.err .no { color: color-mix(in oklab, var(--k-danger) 70%, var(--k-muted)); }
.ln.hit .no { color: var(--k-fg); }
.lines mark { color: inherit; background: color-mix(in oklab, var(--k-warning) 35%, transparent); border-radius: 2px; }
.lines mark.now { background: var(--k-warning); color: #000; outline: 1px solid color-mix(in oklab, var(--k-warning) 60%, black); }
.block-head { position: sticky; top: 0; z-index: 1; display: flex; align-items: center; gap: .5rem; width: 100%; margin: 0; padding: .4rem .75rem; font: 600 .8rem var(--k-font, sans-serif); color: var(--k-fg); text-align: left; background: light-dark(color-mix(in oklab, var(--k-fg) 4%, var(--k-surface, var(--k-bg))), color-mix(in oklab, var(--k-fg) 7%, var(--k-surface, var(--k-bg)))); border: 0; border-top: 1px solid var(--k-line); border-bottom: 1px solid var(--k-line); border-radius: 0; cursor: pointer; filter: none; }
.lines > .block-head:first-child { border-top: 0; }
.block-head .icon { width: 14px; height: 14px; color: var(--tone); }
.block-head.spin .icon { animation: spin 1s linear infinite; }
.block-head .meta { margin-left: auto; color: var(--k-muted); font-weight: 400; font-variant-numeric: tabular-nums; }
.sub { padding: .1rem .75rem .1rem calc(var(--gutter, 4ch) + .8rem); color: color-mix(in oklab, var(--k-danger) 75%, var(--k-muted)); font: 600 .68rem var(--k-font, sans-serif); letter-spacing: .06em; text-transform: uppercase; border-top: 1px dashed color-mix(in oklab, var(--k-danger) 30%, var(--k-line)); }
.note { padding: .3rem .75rem .3rem calc(var(--gutter, 4ch) + .8rem); color: var(--k-muted); font: italic .8rem var(--k-font, sans-serif); }
.more { display: block; margin: .25rem 0 .25rem calc(var(--gutter, 4ch) + .8rem); padding: .15rem .6rem; font: inherit; font-size: .75rem; color: var(--k-primary); background: none; border: 1px dashed var(--k-line); border-radius: var(--k-radius); cursor: pointer; filter: none; }
.logs-foot { display: flex; align-items: center; gap: 1rem; padding: .3rem .75rem; color: var(--k-muted); font-size: .75rem; border-top: 1px solid var(--k-line); }
.logs-foot .grow { flex: 1; }
.latest { position: absolute; right: 1.25rem; bottom: 3rem; z-index: 2; margin: 0; padding: .3rem .75rem; font: inherit; font-size: .8rem; color: var(--k-primary-fg); background: var(--k-primary); border: 0; border-radius: 999px; box-shadow: 0 4px 12px rgb(0 0 0 / .25); cursor: pointer; filter: none; }
.latest[hidden] { display: none; }
.a-b { font-weight: 700; } .a-d { opacity: .65; } .a-i { font-style: italic; } .a-u { text-decoration: underline; }
.a-30, .a-90 { color: var(--k-muted); }
.a-31, .a-91 { color: var(--k-danger); }
.a-32, .a-92 { color: var(--k-ok); }
.a-33, .a-93 { color: light-dark(color-mix(in oklab, var(--k-warning) 80%, black), var(--k-warning)); }
.a-34, .a-94 { color: var(--k-info); }
.a-35, .a-95 { color: light-dark(#9333ea, #c084fc); }
.a-36, .a-96 { color: light-dark(#0e7490, #22d3ee); }
.a-37, .a-97 { color: var(--k-fg); }
`;

const SVG = {
  search: '<circle cx="7" cy="7" r="4.5"/><path d="M10.5 10.5L14 14"/>',
  up: '<path d="M4 10l4-4 4 4"/>',
  down: '<path d="M4 6l4 4 4-4"/>',
  wrap: '<path d="M2 4h12M2 8h9.5a2.5 2.5 0 0 1 0 5H8"/><path d="M9.5 11L8 13l1.5 2"/><path d="M2 12h3"/>',
  copy: '<rect x="5.5" y="5.5" width="8" height="8" rx="1.5"/><path d="M10.5 5.5V3.5A1.5 1.5 0 0 0 9 2H3.5A1.5 1.5 0 0 0 2 3.5V9A1.5 1.5 0 0 0 3.5 10.5h2"/>',
  check: '<path d="M3 8.5l3 3 7-7"/>',
  download: '<path d="M8 2v8M4.5 7L8 10.5 11.5 7M2.5 13.5h11"/>',
  filter: '<path d="M2 3h12L9.5 8.5V13l-3-1.5v-3z"/>',
};

function svgIcon(name) {
  const s = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  s.setAttribute("viewBox", "0 0 16 16");
  s.setAttribute("aria-hidden", "true");
  s.innerHTML = SVG[name];
  return s;
}

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  return e;
}

// An icon button: an SVG or short text, with its name as the tooltip.
function ib(content, title, attrs = {}) {
  const b = el("button", null, { type: "button", class: "ib", title, "aria-label": title, ...attrs });
  b.append(SVG[content] ? svgIcon(content) : el("span", content, { class: "mono" }));
  return b;
}

// ANSI escapes: colours and weights (SGR) are kept as classes, anything
// else (cursor moves, titles) is dropped.
const SGR = /\x1b\[([0-9;]*)m/g;
const OTHER_ESC = /\x1b\[[0-9;?]*[A-Za-ln-z]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][A-Za-z0-9]|\x1b[=>]/g;

// ansi splits a line into its plain text and segments of it with the
// classes their escapes give.
function ansi(line) {
  line = line.replace(OTHER_ESC, "");
  if (!line.includes("\x1b")) return { text: line, segs: [{ text: line, cls: "" }] };
  const segs = [];
  let st = { fg: 0, b: false, d: false, i: false, u: false };
  const cls = () => [st.fg && `a-${st.fg}`, st.b && "a-b", st.d && "a-d", st.i && "a-i", st.u && "a-u"].filter(Boolean).join(" ");
  let at = 0;
  for (const m of line.matchAll(SGR)) {
    if (m.index > at) segs.push({ text: line.slice(at, m.index), cls: cls() });
    at = m.index + m[0].length;
    const codes = m[1] === "" ? [0] : m[1].split(";").map(Number);
    for (let i = 0; i < codes.length; i++) {
      const c = codes[i];
      if (c === 0) st = { fg: 0, b: false, d: false, i: false, u: false };
      else if (c === 1) st.b = true;
      else if (c === 2) st.d = true;
      else if (c === 3) st.i = true;
      else if (c === 4) st.u = true;
      else if (c === 22) st.b = st.d = false;
      else if (c === 23) st.i = false;
      else if (c === 24) st.u = false;
      else if ((c >= 30 && c <= 37) || (c >= 90 && c <= 97)) st.fg = c;
      else if (c === 39) st.fg = 0;
      else if (c === 38 || c === 48) i += codes[i + 1] === 5 ? 2 : codes[i + 1] === 2 ? 4 : 0; // 256 and true colours: not kept
    }
  }
  if (at < line.length) segs.push({ text: line.slice(at), cls: cls() });
  const text = segs.map((s) => s.text).join("");
  return { text, segs: segs.filter((s) => s.text) };
}

// paint draws segments, marking the ranges [start, end) of the plain text.
function paint(segs, ranges) {
  const out = document.createDocumentFragment();
  let at = 0;
  let r = 0;
  for (const s of segs) {
    const end = at + s.text.length;
    const box = s.cls ? el("span", null, { class: s.cls }) : out;
    let i = at;
    while (i < end) {
      while (r < ranges.length && ranges[r][1] <= i) r++;
      const hit = r < ranges.length && ranges[r][0] <= i;
      const stop = Math.min(end, hit ? ranges[r][1] : r < ranges.length ? ranges[r][0] : end);
      const piece = s.text.slice(i - at, stop - at);
      box.append(hit ? el("mark", piece) : document.createTextNode(piece));
      i = stop;
    }
    if (box !== out) out.append(box);
    at = end;
  }
  return out;
}

// LogView shows a run's logs. host gives what the run's element knows:
//   get(path, params)  the plugin's API, for this run (a promise of JSON)
//   text(path, params) the same, as text
//   run()              the run as last read
//   entries()          [key, step, title] of the steps and handlers, in order
//   icon(status), label(status), tone(status), duration(start, end),
//   active(status)                    the run's own helpers
//   pick(key)          a step was picked here (null: none), for the details
//   fileName           the base of downloaded files' names
export class LogView {
  #host;
  #source = "all"; // "all", "run" or a step's key
  #stream = "all"; // "all", "stdout" or "stderr"
  #query = "";
  #caseful = false;
  #regex = false;
  #only = false; // only lines that match
  #wrap = false;
  #now = -1; // the match gone to
  #parts = new Map(); // log id -> {lines, from, total, state: "loading"|"ok"|"none"|"error", done, error}
  #timer = 0;
  #shown = false;
  #ui;

  constructor(host) {
    this.#host = host;
    this.#build();
  }

  get element() {
    return this.#ui.root;
  }

  // show starts or stops the view (asking for logs only while it shows).
  show(on) {
    this.#shown = on;
    this.#ui.root.hidden = !on;
    clearTimeout(this.#timer);
    if (on) {
      this.#sync();
      this.#load();
    }
  }

  // source sets what is shown: "all", "run" or a step's key.
  setSource(source) {
    if (source === this.#source) return;
    this.#source = source;
    this.#now = -1;
    this.#follow = true;
    if (this.#shown) {
      this.#sync();
      this.#load();
    }
  }

  get source() {
    return this.#source;
  }

  // refresh follows a new read of the run: steps that started get their
  // logs, steps that ended a last ask.
  refresh() {
    if (!this.#shown) return;
    this.#sync();
    this.#load();
  }

  focusSearch() {
    this.#ui.input.focus();
    this.#ui.input.select();
  }

  // --- the parts that stay

  #build() {
    const root = el("section", null, { class: "logs", "aria-label": "Logs", hidden: true });
    const bar = el("div", null, { class: "logs-bar" });
    const select = el("select", null, { "aria-label": "Logs of" });
    select.addEventListener("change", () => {
      const v = select.value;
      this.setSource(v);
      this.#host.pick(v === "all" || v === "run" ? null : v);
    });
    const state = el("span", null, { class: "logs-state" });
    const streams = el("div", null, { class: "seg", role: "group", "aria-label": "Streams" });
    for (const [v, t] of [["all", "All"], ["stdout", "stdout"], ["stderr", "stderr"]]) {
      const b = el("button", t, { type: "button", "data-v": v, "aria-pressed": String(v === this.#stream) });
      b.addEventListener("click", () => {
        this.#stream = v;
        for (const x of streams.children) x.setAttribute("aria-pressed", String(x.dataset.v === v));
        this.#now = -1;
        this.#render();
      });
      streams.append(b);
    }

    const find = el("label", null, { class: "find" });
    const input = el("input", null, { type: "search", placeholder: "Search logs", "aria-label": "Search logs", spellcheck: "false", autocomplete: "off" });
    const count = el("span", "", { class: "count", "aria-live": "polite" });
    const prev = ib("up", "Previous match (Shift+Enter)");
    const next = ib("down", "Next match (Enter)");
    const caseful = ib("Aa", "Match case", { "aria-pressed": "false" });
    const regex = ib(".*", "Regular expression", { "aria-pressed": "false" });
    const only = ib("filter", "Only matching lines", { "aria-pressed": "false" });
    let typing = 0;
    input.addEventListener("input", () => {
      clearTimeout(typing);
      typing = setTimeout(() => {
        this.#query = input.value;
        this.#now = -1;
        this.#render();
        this.#go(0);
      }, 120);
    });
    input.addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        this.#go(e.shiftKey ? -1 : 1);
      } else if (e.key === "Escape" && input.value) {
        e.preventDefault(); // clears the search, not the dialog
        input.value = "";
        this.#query = "";
        this.#render();
      }
    });
    prev.addEventListener("click", () => this.#go(-1));
    next.addEventListener("click", () => this.#go(1));
    const flip = (b, set) =>
      b.addEventListener("click", () => {
        const on = b.getAttribute("aria-pressed") !== "true";
        b.setAttribute("aria-pressed", String(on));
        set(on);
        this.#now = -1;
        this.#render();
        if (this.#query) this.#go(0);
      });
    flip(caseful, (on) => (this.#caseful = on));
    flip(regex, (on) => (this.#regex = on));
    flip(only, (on) => (this.#only = on));
    find.append(svgIcon("search"), input, count, prev, next, caseful, regex, only);

    const tools = el("div", null, { class: "tools" });
    const wrap = ib("wrap", "Wrap long lines", { "aria-pressed": "false" });
    wrap.addEventListener("click", () => {
      this.#wrap = !this.#wrap;
      wrap.setAttribute("aria-pressed", String(this.#wrap));
      root.classList.toggle("wrap", this.#wrap);
    });
    const copy = ib("copy", "Copy the lines shown");
    copy.addEventListener("click", () => this.#copy(copy));
    const download = ib("download", "Download the log");
    download.addEventListener("click", () => this.#download(download));
    tools.append(wrap, copy, download);
    bar.append(select, state, streams, el("span", null, { class: "grow" }), find, tools);

    const scroll = el("div", null, { class: "logs-scroll", tabindex: "0" });
    const lines = el("div", null, { class: "lines" });
    scroll.append(lines);
    const latest = el("button", "↓ Jump to latest", { type: "button", class: "latest", hidden: true });
    latest.addEventListener("click", () => {
      this.#follow = true;
      scroll.scrollTop = scroll.scrollHeight;
      latest.hidden = true;
    });
    scroll.addEventListener("scroll", () => {
      // Following stops when the user scrolls up, and starts again at the
      // bottom.
      const atEnd = scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < 24;
      this.#follow = atEnd;
      if (atEnd) latest.hidden = true;
    });
    const stage = el("div", null, { class: "logs-scroll-wrap" });
    stage.style.cssText = "position: relative; display: grid; min-height: 0;";
    stage.append(scroll, latest);
    const foot = el("div", null, { class: "logs-foot" });
    root.append(bar, stage, foot);
    root.addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "f") {
        e.preventDefault();
        this.focusSearch();
      }
    });
    this.#ui = { root, select, state, input, count, prev, next, scroll, lines, latest, foot, copy, download };
  }

  #follow = true;

  // --- what is shown

  // blocks are what the source shows: [{key, step, title, ids}], one for
  // the run's log or a step, one a step for all.
  #blocks() {
    const ids = (s) => ["stdout", "stderr"].filter((st) => this.#stream === "all" || this.#stream === st).map((st) => `${s.id}\u0000${st}`);
    const { run, steps } = this.#host.logs();
    if (this.#source === "run" || (!steps && run)) return [{ key: "run", step: null, title: "Run", ids: [RUN_LOG] }];
    if (!steps) return [];
    const all = this.#host.entries();
    if (this.#source === "all") return all.map(([key, step, title]) => ({ key, step, title, ids: ids(step) }));
    const e = all.find(([key]) => key === this.#source);
    return e ? [{ key: e[0], step: e[1], title: e[2], ids: ids(e[1]) }] : [];
  }

  // sync brings the dropdown and the state shown up to date with the run.
  #sync() {
    const h = this.#host;
    const { select, state } = this.#ui;
    const { run, steps } = h.logs();
    const opts = [
      ...(steps ? [["all", "All steps"]] : []),
      ...(run ? [["run", "Run log"]] : []),
      ...(steps ? h.entries().map(([key, s, title]) => [key, `${title} · ${h.label(s.status, s.statusLabel)}`]) : []),
    ];
    if (select.options.length !== opts.length || [...select.options].some((o, i) => o.value !== opts[i][0] || o.textContent !== opts[i][1])) {
      select.replaceChildren(...opts.map(([v, t]) => el("option", t, { value: v })));
    }
    if (!opts.some(([v]) => v === this.#source)) this.#source = opts[0]?.[0] ?? "run";
    select.value = this.#source;
    const step = this.#source === "all" || this.#source === "run" ? null : h.entries().find(([k]) => k === this.#source)?.[1];
    const status = step ? step.status : h.run().status;
    const live = h.active(status) && status !== "not_started";
    state.className = `logs-state t-${h.tone(status)}${status === "running" ? " spin" : ""}`;
    state.replaceChildren(h.icon(status), h.label(status, step ? step.statusLabel : h.run().statusLabel), ...(live ? [el("span", "Live", { class: "live", title: "New lines appear as they are written" })] : []));
  }

  // --- reading the logs

  // load asks for what the source shows and is not read yet, and again for
  // what a running step adds; then draws it.
  async #load() {
    clearTimeout(this.#timer);
    const asks = [];
    for (const b of this.#blocks()) {
      if (b.step && !b.step.startedAt) continue;
      const active = b.step ? this.#host.active(b.step.status) : this.#host.active(this.#host.run().status);
      for (const id of b.ids) {
        const p = this.#parts.get(id);
        if (!p) asks.push(this.#read(id, null, active));
        else if (p.state === "ok" && !p.done) asks.push(this.#read(id, p.from + p.lines.length, active));
        else if (p.state === "none" && active) asks.push(this.#read(id, null, active));
      }
    }
    const sig = () => [...this.#parts.values()].map((p) => `${p.state}${p.from}+${p.lines.length}`).join();
    const before = sig();
    if (asks.length) await Promise.all(asks);
    // Drawn again when something changed, or the steps did (a refresh).
    if (this.#shown && (sig() !== before || !asks.length || this.#drawn !== this.#stamp())) this.#render();
    // Asked again while something shown is going.
    const going = this.#blocks().some((b) => (b.step ? this.#host.active(b.step.status) && b.step.startedAt : this.#host.active(this.#host.run().status)));
    const unread = [...this.#parts.values()].some((p) => p.state === "ok" && !p.done);
    if (this.#shown && (going || unread)) this.#timer = setTimeout(() => this.#load(), POLL);
  }

  // read asks for log id from line offset on (null: its last page). A log whose
  // step was over when asked is done once read to its end.
  async #read(id, offset, active) {
    const params = id === RUN_LOG ? {} : { step: id.split("\u0000")[0], stream: id.split("\u0000")[1] };
    let p = this.#parts.get(id);
    if (!p) {
      p = { lines: [], from: 0, total: 0, state: "loading", done: false };
      this.#parts.set(id, p);
    }
    try {
      const ans = await this.#host.get("/log", offset == null ? params : { ...params, offset });
      if (offset != null && ans.from === offset) {
        p.lines.push(...ans.lines);
      } else {
        // The tail, or a log that is not the one read so far (it began again).
        p.lines = ans.lines;
        p.from = ans.from;
      }
      p.total = ans.total;
      p.state = "ok";
      p.done = !active && p.from + p.lines.length >= p.total;
    } catch (err) {
      // No log yet (a step only just started) or none at all.
      p.state = err.status === 404 ? "none" : "error";
      p.error = err.message;
      p.done = !active;
    }
  }

  // earlier reads the lines of log id before those read.
  async #earlier(id) {
    const p = this.#parts.get(id);
    const offset = Math.max(0, p.from - PAGE);
    const params = id === RUN_LOG ? {} : { step: id.split("\u0000")[0], stream: id.split("\u0000")[1] };
    const keep = this.#ui.scroll.scrollHeight - this.#ui.scroll.scrollTop;
    try {
      const ans = await this.#host.get("/log", { ...params, offset });
      if (ans.from === offset) {
        p.lines = [...ans.lines.slice(0, p.from - offset), ...p.lines];
        p.from = offset;
      }
    } catch (err) {
      console.warn("workflows: earlier lines:", err);
    }
    this.#follow = false;
    this.#render();
    this.#ui.scroll.scrollTop = this.#ui.scroll.scrollHeight - keep;
  }

  // --- drawing

  // matcher finds the search's matches in a line: [start, end) ranges.
  #matcher() {
    const q = this.#query;
    this.#ui.input.classList.remove("bad");
    if (!q) return null;
    let re;
    try {
      re = new RegExp(this.#regex ? q : q.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), this.#caseful ? "g" : "gi");
    } catch {
      this.#ui.input.classList.add("bad");
      return null;
    }
    return (text) => {
      const out = [];
      re.lastIndex = 0;
      for (let m; (m = re.exec(text)); ) {
        if (m[0] === "") {
          re.lastIndex++;
          continue;
        }
        out.push([m.index, m.index + m[0].length]);
        if (out.length > 1000) break;
      }
      return out;
    };
  }

  #drawn = "";

  // stamp is what the drawing rests on besides the lines: the source and
  // the steps' states.
  #stamp() {
    return `${this.#source}|${this.#stream}|${this.#host.entries().map(([k, s]) => `${k}:${s.status}:${s.finishedAt ?? ""}`).join()}`;
  }

  #render() {
    if (!this.#shown) return;
    this.#drawn = this.#stamp();
    const h = this.#host;
    const { scroll, lines, latest, foot, count, prev, next, copy, download } = this.#ui;
    const was = { top: scroll.scrollTop, height: lines.childElementCount };
    const match = this.#matcher();
    const out = document.createDocumentFragment();
    let shown = 0;
    let hits = 0;
    let widest = 1;
    const blocks = this.#blocks();
    const filtering = this.#only && match;
    for (const b of blocks) {
      // A block is drawn apart, so that one with no lines matching can be
      // left out when only those show.
      const blk = document.createDocumentFragment();
      const before = shown;
      if (this.#source === "all") {
        const s = b.step;
        const head = el("button", null, {
          type: "button",
          class: `block-head t-${h.tone(s.status)}${s.status === "running" ? " spin" : ""}`,
          title: `Show only ${b.title}`,
        });
        const n = b.ids.reduce((a, id) => a + (this.#parts.get(id)?.total ?? 0), 0);
        const start = s.startedAt ? new Date(s.startedAt) : null;
        const meta = [s.startedAt ? `${num.format(n)} line${n === 1 ? "" : "s"}` : "", start ? h.duration(start, s.finishedAt ? new Date(s.finishedAt) : null) : ""].filter(Boolean).join(" · ");
        head.append(h.icon(s.status), b.title, el("span", meta, { class: "meta" }));
        head.addEventListener("click", () => {
          this.setSource(b.key);
          h.pick(b.key);
        });
        blk.append(head);
      }
      if (b.step && !b.step.startedAt) {
        if (!filtering) out.append(blk, el("div", b.step.status === "skipped" ? "Skipped." : this.#host.active(this.#host.run().status) ? "Not started yet." : "Didn't run.", { class: "note" }));
        continue;
      }
      let any = false;
      for (const id of b.ids) {
        const p = this.#parts.get(id);
        const err = id.endsWith("\u0000stderr");
        if (!p || p.state === "loading") {
          blk.append(el("div", "Loading…", { class: "note" }));
          any = true;
          continue;
        }
        if (p.state === "error") {
          blk.append(el("div", `Cannot read ${err ? "stderr" : id === RUN_LOG ? "the log" : "stdout"}: ${p.error}`, { class: "note" }));
          any = true;
          continue;
        }
        if (p.state !== "ok" || !p.lines.length) continue;
        // stderr after stdout shown is set apart: its lines are numbered
        // anew. The label waits for a line of it to show.
        let label = err && shown > before ? el("div", "stderr", { class: "sub" }) : null;
        any = true;
        if (p.from > 0) {
          const more = el("button", `Load earlier lines (${num.format(p.from)} more)`, { type: "button", class: "more" });
          more.addEventListener("click", () => this.#earlier(id));
          blk.append(more);
        }
        widest = Math.max(widest, String(p.from + p.lines.length).length);
        p.lines.forEach((raw, i) => {
          const { text, segs } = ansi(raw);
          const ranges = match ? match(text) : [];
          if (this.#only && match && !ranges.length) return;
          const row = el("div", null, { class: `ln${err ? " err" : ""}${ranges.length ? " hit" : ""}` });
          const tx = el("span", null, { class: "tx" });
          tx.append(paint(segs, ranges));
          // Each mark knows its place among all the view's matches.
          for (const m of tx.querySelectorAll("mark")) m.dataset.hit = String(hits++);
          row.append(el("span", String(p.from + i + 1), { class: "no" }), tx);
          if (err) row.title = "stderr";
          if (label) blk.append(label);
          label = null;
          blk.append(row);
          shown++;
        });
      }
      if (filtering && shown === before) continue;
      if (!any) blk.append(el("div", h.active(b.step?.status ?? h.run().status) ? "No output yet." : "No output.", { class: "note" }));
      out.append(blk);
    }
    if (!out.childNodes.length) out.append(el("div", filtering ? "No line matches." : "Nothing to show.", { class: "note" }));
    lines.style.setProperty("--gutter", `${widest + 3}ch`);
    lines.replaceChildren(out);

    // Matches: the count, and the one gone to marked again.
    this.#hits = hits;
    if (this.#now >= hits) this.#now = hits - 1;
    count.textContent = this.#query ? (hits ? `${this.#now >= 0 ? this.#now + 1 : 0} of ${num.format(hits)}${hits > 1000 ? "+" : ""}` : "No matches") : "";
    prev.disabled = next.disabled = !hits;
    this.#mark(false);

    // Following: the end stays in view as lines come; else they are
    // announced.
    if (this.#follow && this.#now < 0) scroll.scrollTop = scroll.scrollHeight;
    else {
      scroll.scrollTop = was.top;
      if (lines.childElementCount > was.height && was.height) latest.hidden = false;
    }
    const total = [...blocks.flatMap((b) => b.ids)].reduce((a, id) => a + (this.#parts.get(id)?.total ?? 0), 0);
    const read = [...blocks.flatMap((b) => b.ids)].reduce((a, id) => a + (this.#parts.get(id)?.lines.length ?? 0), 0);
    foot.replaceChildren(
      el("span", read < total ? `${num.format(read)} of ${num.format(total)} lines loaded` : `${num.format(total)} line${total === 1 ? "" : "s"}`),
      el("span", this.#query && this.#only ? `${num.format(shown)} matching` : ""),
      el("span", null, { class: "grow" }),
      el("span", this.#query && read < total ? "Search covers the lines loaded" : this.#stream !== "all" || this.#source === "run" ? "" : this.#source === "all" ? "stdout, then stderr, of each step" : "stdout, then stderr"),
    );
    copy.disabled = download.disabled = !total;
  }

  #hits = 0;

  // go moves to the next (1) or previous (-1) match, or the first one (0).
  // With none gone to yet, next and previous start from the top of what is
  // in view.
  #go(dir) {
    if (!this.#hits) return;
    if (dir === 0) {
      this.#now = 0;
    } else if (this.#now < 0) {
      const top = this.#ui.scroll.getBoundingClientRect().top;
      const marks = [...this.#ui.lines.querySelectorAll("mark")];
      const i = marks.findIndex((m) => m.getBoundingClientRect().top >= top);
      this.#now = dir < 0 ? (i <= 0 ? this.#hits - 1 : i - 1) : Math.max(0, i);
    } else {
      this.#now = (this.#now + dir + this.#hits) % this.#hits;
    }
    this.#follow = false;
    this.#mark(true);
    const { count } = this.#ui;
    count.textContent = `${this.#now + 1} of ${num.format(this.#hits)}`;
  }

  #mark(scroll) {
    const { lines } = this.#ui;
    lines.querySelector("mark.now")?.classList.remove("now");
    if (this.#now < 0) return;
    const m = lines.querySelector(`mark[data-hit="${this.#now}"]`);
    if (!m) return;
    m.classList.add("now");
    if (scroll) m.scrollIntoView({ block: "center", inline: "nearest" });
  }

  // --- copy and download

  // text is the plain text of the lines shown, as copied.
  #text() {
    const match = this.#only ? this.#matcher() : null;
    const out = [];
    for (const b of this.#blocks()) {
      const head = this.#source === "all";
      const body = [];
      for (const id of b.ids) {
        const p = this.#parts.get(id);
        for (const raw of p?.lines ?? []) {
          const { text } = ansi(raw);
          if (!match || match(text).length) body.push(text);
        }
      }
      if (head && body.length) out.push(`== ${b.title} ==`);
      out.push(...body);
    }
    return out.join("\n");
  }

  async #copy(button) {
    const text = this.#text();
    let ok = false;
    try {
      await navigator.clipboard.writeText(text);
      ok = true;
    } catch {
      // The frame may not be let at the clipboard: the old way.
      const ta = el("textarea");
      ta.value = text;
      ta.style.cssText = "position: fixed; opacity: 0;";
      document.body.append(ta);
      ta.select();
      try {
        ok = document.execCommand("copy");
      } catch {
        ok = false;
      }
      ta.remove();
    }
    this.#flash(button, ok ? "Copied" : "Copy failed");
  }

  // download saves the whole of the logs the source shows, read again from
  // the engine (not only the lines loaded), each step's under a heading for all.
  async #download(button) {
    button.disabled = true;
    try {
      const parts = [];
      for (const b of this.#blocks()) {
        if (b.step && !b.step.startedAt) continue;
        for (const id of b.ids) {
          const params = id === RUN_LOG ? {} : { step: id.split("\u0000")[0], stream: id.split("\u0000")[1] };
          const text = await this.#host.text("/log/file", params).catch(() => "");
          if (!text) continue;
          if (this.#source === "all" || b.ids.length > 1) parts.push(`== ${b.title}${params.stream ? ` (${params.stream})` : ""} ==`);
          parts.push(text.replace(/\n$/, ""));
        }
      }
      const name = `${this.#host.fileName}-${this.#source === "all" ? "all" : this.#source === "run" ? "run" : this.#source.replace(/[^A-Za-z0-9._-]+/g, "_")}.log`;
      const url = URL.createObjectURL(new Blob([parts.join("\n") + "\n"], { type: "text/plain" }));
      const a = el("a", null, { href: url, download: name });
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 10000);
      this.#flash(button, "Downloaded");
    } catch (err) {
      this.#flash(button, `Download failed: ${err.message}`);
    } finally {
      button.disabled = false;
    }
  }

  // flash shows what a button did, in its tooltip and icon, for a moment.
  #flash(button, what) {
    const title = button.title;
    const old = button.firstChild;
    button.title = what;
    if (/^(Copied|Downloaded)$/.test(what)) button.replaceChildren(svgIcon("check"));
    setTimeout(() => {
      button.title = title;
      button.replaceChildren(old);
    }, 1500);
  }

  stop() {
    clearTimeout(this.#timer);
    this.#shown = false;
  }
}
