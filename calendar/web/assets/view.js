// The calendar the plugin's page and the catalog's Calendar tab show: a
// month, a week with its hours, a timeline of rows side by side, or the
// coming days as a list, of the events of every layer the viewer has on, in
// the viewer's time zone (the page's clock, opts.clock). The viewer turns layers on and off beside it;
// their choices are kept on the server (PUT /prefs), or for the visit only
// when they keep none (guests). Where it is, the view and a date, and for a
// timeline its scale and rows, is the fragment (#week/2027-01-11,
// #timeline/2027-01-01/weeks/owner), so it can be linked to and the tab keeps
// it with the page.

const VIEWS = { month: "Month", week: "Week", timeline: "Timeline", agenda: "Agenda" };
// A timeline's scales, its zooms out to in, named by what they show best
// (its Scale; − and + step through them), and how wide a day is at each in
// pixels: a bar is as long as its event, so zoom
// is how a title gets room. And what its rows are: one a layer, one an
// owner (a team), or one an entity (such as a schedule).
export const SCALES = { quarters: 6, months: 16, weeks: 40, days: 96, hours: 240 };
const SCALE_NAMES = { quarters: "Quarters", months: "Months", weeks: "Weeks", days: "Days", hours: "Hours" };
const SCALE = "days";
const MIN_BAR_PX = 24;
const MAX_TIMELINE_DAYS = 364; // the API takes at most 366
const ROWS = { layer: "Layer", owner: "Owner", entity: "Entity" };
const AGENDA_DAYS = 30;
const MAX_PER_DAY = 3; // events a month's day shows before "more"
const START_HOUR = 7; // where a week's hours open
const DAY_MS = 86_400_000;
const COLORS = new Set(["blue", "green", "red", "orange", "yellow", "purple", "teal", "gray"]);

// Times here are wall clocks: Dates whose UTC fields are the clock in the
// viewer's zone (clock.wall), so day math is in calendar days that no
// summer time moves, and they are written as UTC.
const timeFmt = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit", timeZone: "UTC" });
const dayFmt = new Intl.DateTimeFormat(undefined, { weekday: "short", day: "numeric", month: "short", timeZone: "UTC" });
const longDayFmt = new Intl.DateTimeFormat(undefined, { weekday: "long", day: "numeric", month: "long", year: "numeric", timeZone: "UTC" });
const monthFmt = new Intl.DateTimeFormat(undefined, { month: "long", year: "numeric", timeZone: "UTC" });
const rangeFmt = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" });
const hourFmt = new Intl.DateTimeFormat(undefined, { hour: "numeric", timeZone: "UTC" });
const weekdayFmt = new Intl.DateTimeFormat(undefined, { weekday: "short", timeZone: "UTC" });
const whenFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short", timeZone: "UTC" });

// firstWeekday is the day weeks start on in the viewer's locale, as
// Date.getDay counts (0 is Sunday); Monday where the browser cannot say.
export const firstWeekday = (() => {
  try {
    const loc = new Intl.Locale(navigator.language);
    const info = loc.getWeekInfo?.() ?? loc.weekInfo;
    if (info?.firstDay) return info.firstDay % 7;
  } catch {}
  return 1;
})();

// clock turns moments into wall clocks in the viewer's zone and back: the
// browser's zone until calendarView is given the page's (time.js).
const browserClock = {
  wall: (d) => new Date(Date.UTC(d.getFullYear(), d.getMonth(), d.getDate(), d.getHours(), d.getMinutes(), d.getSeconds())),
  unwall: (w) => new Date(w.getUTCFullYear(), w.getUTCMonth(), w.getUTCDate(), w.getUTCHours(), w.getUTCMinutes(), w.getUTCSeconds()),
  zone: "",
};
let clock = browserClock;
// useClock sets the zone the calendar is in: {wall, unwall, zone}.
export function useClock(c) {
  clock = c?.wall && c?.unwall ? c : browserClock;
}
// now is the wall clock now.
export const now = () => clock.wall(new Date());

// Dates are wall midnights.
const ymd = (y, m, d, h = 0) => new Date(Date.UTC(y, m, d, h));
export const startOfDay = (d) => ymd(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate());
export const addDays = (d, n) => ymd(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate() + n);
export const startOfWeek = (d) => addDays(startOfDay(d), -((d.getUTCDay() - firstWeekday + 7) % 7));
const pad = (n) => String(n).padStart(2, "0");
export const isoDate = (d) => `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`;

// parseDate reads YYYY-MM-DD as a wall midnight, or null.
export function parseDate(s) {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s ?? "");
  if (!m) return null;
  const d = ymd(+m[1], +m[2] - 1, +m[3]);
  return isoDate(d) === s ? d : null;
}

// rfc3339 is the moment the wall clock d is in the viewer's zone, as the
// API wants.
export function rfc3339(d) {
  return clock.unwall(d).toISOString().replace(/\.\d{3}Z$/, "Z");
}

// timelineWindow answers the days a timeline loads around anchor, [from,
// to): about three of its box's widths at dayPx pixels a day, whole weeks,
// so it scrolls a while each way before it loads more.
export function timelineWindow(anchor, dayPx, width) {
  const days = Math.min(Math.max(Math.ceil((3 * width) / dayPx), 14), MAX_TIMELINE_DAYS);
  const half = Math.ceil(days / 2);
  const from = startOfWeek(addDays(anchor, -half));
  const to = addDays(startOfWeek(addDays(anchor, half)), 7);
  return [from, Math.round((to - from) / DAY_MS) > MAX_TIMELINE_DAYS ? addDays(to, -7) : to];
}

// zoomed answers the scale a zoom in (1) or out (-1) from scale makes,
// kept to SCALES.
export function zoomed(scale, by) {
  const order = Object.keys(SCALES);
  const i = order.indexOf(scale);
  return order[Math.min(Math.max((i < 0 ? order.indexOf(SCALE) : i) + by, 0), order.length - 1)];
}

// marks answers what a timeline marks at scale: hours under the
// days, or under months the days by name, their dates, or the weeks.
export function marks(scale) {
  return { hours: "hours", days: "days", weeks: "dates" }[scale] ?? "weeks";
}

// range answers the days a view of anchor shows, [from, to); not a
// timeline's, which timelineWindow answers.
export function range(view, anchor) {
  switch (view) {
    case "month": {
      const from = startOfWeek(ymd(anchor.getUTCFullYear(), anchor.getUTCMonth(), 1));
      return [from, addDays(from, 42)];
    }
    case "week": {
      const from = startOfWeek(anchor);
      return [from, addDays(from, 7)];
    }
    default:
      return [startOfDay(anchor), addDays(anchor, AGENDA_DAYS)];
  }
}

// headingOf names what a view shows. A month is its anchor's: its first
// weeks can start in the month before.
export function headingOf(view, anchor) {
  if (view === "month") return monthFmt.format(anchor);
  const [from, to] = range(view, anchor);
  return rangeFmt.formatRange(from, addDays(to, -1));
}

// step moves anchor a view's length, by forward -1 or 1; not a
// timeline's, which scrolls.
export function step(view, anchor, by) {
  switch (view) {
    case "month":
      return ymd(anchor.getUTCFullYear(), anchor.getUTCMonth() + by, 1);
    case "week":
      return addDays(anchor, 7 * by);
    default:
      return addDays(anchor, AGENDA_DAYS * by);
  }
}

// readHash reads #<view>/<date>, and for a timeline /<scale>/<rows>; what
// is missing or wrong is today's month, days and a row a layer.
export function readHash(hash) {
  const [v, d, scale, rows] = (hash ?? "").replace(/^#/, "").split("/");
  return {
    view: Object.hasOwn(VIEWS, v) ? v : "month",
    anchor: parseDate(d) ?? startOfDay(now()),
    scale: Object.hasOwn(SCALES, scale) ? scale : SCALE,
    rows: Object.hasOwn(ROWS, rows) ? rows : "layer",
  };
}

// writeHash is where a view is, as readHash reads it.
export function writeHash({ view, anchor, scale, rows }) {
  return `#${view}/${isoDate(anchor)}${view === "timeline" ? `/${scale}/${rows}` : ""}`;
}

// rowsOf groups a timeline's events into rows by what by names, in order:
// layers as the layers come, owners and entities by name, then the events
// without one. Each row is {key, ref, layer, events}.
export function rowsOf(evs, layers, by) {
  const m = new Map();
  for (const ev of evs) {
    const key = by === "layer" ? ev.layer : (ev[by] ?? "");
    if (!m.has(key)) m.set(key, { key, ref: by === "layer" ? null : key || null, layer: by === "layer" ? layers.get(key) : null, events: [] });
    m.get(key).events.push(ev);
  }
  const order = [...layers.keys()];
  return [...m.values()].sort((a, b) => by === "layer"
    ? order.indexOf(a.key) - order.indexOf(b.key)
    : (!a.key - !b.key) || refName(a.key).localeCompare(refName(b.key)));
}

// position answers where t is across days days from from, 0 to 1, by the
// day it is on and how far into it, so a summer time change does not move
// the days' lines.
export function position(t, from, days) {
  const d = startOfDay(t);
  const i = Math.round((d - from) / DAY_MS);
  return (i + (t - d) / (addDays(d, 1) - d)) / days;
}

// prepare reads an event's times: whole days are dates, the end not
// included; others moments, as wall clocks in the viewer's zone. A timed event a day or longer is drawn with
// the whole days, as calendars do.
const wallOf = (iso) => {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? d : clock.wall(d);
};

export function prepare(e) {
  const s = e.allDay ? parseDate(e.start) : wallOf(e.start);
  const t = e.allDay ? parseDate(e.end) : wallOf(e.end);
  if (!s || !t || Number.isNaN(s.getTime()) || Number.isNaN(t.getTime()) || t <= s) return null;
  return { ...e, s, t, long: e.allDay || t - s >= DAY_MS };
}

// days answers the days ev falls on, from its start's to its last moment's.
export function days(ev) {
  const out = [];
  const last = startOfDay(new Date(ev.t.getTime() - 1));
  for (let d = startOfDay(ev.s); d <= last; d = addDays(d, 1)) out.push(d);
  return out;
}

// lanes places each of a day's timed segments [{s, t}] side by side where
// they overlap: lane, and lanes, how many its cluster of overlaps needs.
export function lanes(segs) {
  segs.sort((a, b) => a.s - b.s || b.t - a.t);
  let cluster = [];
  let ends = [];
  let clusterEnd = -Infinity;
  const close = () => {
    for (const x of cluster) x.lanes = ends.length;
    cluster = [];
    ends = [];
  };
  for (const x of segs) {
    if (x.s >= clusterEnd) close();
    let lane = ends.findIndex((end) => end <= x.s);
    if (lane < 0) lane = ends.push(0) - 1;
    ends[lane] = x.t;
    x.lane = lane;
    cluster.push(x);
    clusterEnd = Math.max(clusterEnd, x.t);
  }
  close();
  return segs;
}

function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v === true ? "" : v);
  }
  n.append(...kids.flat().filter((k) => k != null && k !== false));
  return n;
}

const colorClass = (c) => `c-${COLORS.has(c) ? c : "gray"}`;
export const refName = (ref) => ref.replace(/^[a-z.]+:default\//, "").replace(/^[a-z.]+:/, "");

// hours is s to t on one day, t up to its midnight; formatRange would
// give an end at midnight the next day's date.
const hours = (s, t) => `${timeFmt.format(s)} – ${timeFmt.format(t)}`;

// when says when ev is, in words.
function when(ev) {
  if (ev.allDay) {
    const last = addDays(ev.t, -1);
    return last > ev.s ? `${longDayFmt.format(ev.s)} – ${longDayFmt.format(last)}` : longDayFmt.format(ev.s);
  }
  if (isoDate(ev.s) === isoDate(new Date(ev.t.getTime() - 1))) return `${longDayFmt.format(ev.s)}, ${hours(ev.s, ev.t)}`;
  return `${whenFmt.format(ev.s)} – ${whenFmt.format(ev.t)}`;
}

// calendarView draws the calendar into root. opts:
//   - fetch(path, init): a request to the plugin's API, such as "/events?…"
//   - entity: only the events about this entity ref, for its tab
//   - href(path): what a link to a page of the site opens, and go(path)
//     opens it, for a frame that cannot follow links itself
//   - entityPath(ref): the page of an entity
//   - keymap.set(keys, f): where the view's shortcuts are listened for
export function calendarView(root, opts) {
  useClock(opts.clock);
  const state = { ...readHash(location.hash), data: null, error: null, loading: false, choices: null, canSave: true };
  let seq = 0;
  let scrolled = false;
  // A timeline's window, the days loaded, and the moment to keep in its box
  // once drawn, at x pixels from the box's left edge past the row names.
  let window_ = null;
  let focus = null;

  const body = el("div", { class: "cal-body" });
  const notes = el("div", { class: "cal-notes", role: "status" });
  const layerList = el("ul", { class: "cal-layer-list" });
  const title = el("h2", { class: "cal-title", "aria-live": "polite" });
  const viewButtons = Object.entries(VIEWS).map(([v, label]) =>
    el("button", { type: "button", "data-view": v, onclick: () => go(v, state.anchor) }, label));
  const rowSelect = el("select", { class: "cal-select", onchange: (e) => { state.rows = e.target.value; keep(); go("timeline", state.anchor); } },
    Object.entries(ROWS).map(([v, label]) => el("option", { value: v }, label)));
  const scaleSelect = el("select", { class: "cal-select", onchange: (e) => zoom(0, null, e.target.value) },
    Object.keys(SCALES).map((v) => el("option", { value: v }, SCALE_NAMES[v])));
  const zoomOut = el("button", { type: "button", class: "cal-icon", "aria-label": "Zoom out", title: "Zoom out (-)", onclick: () => zoom(-1) }, "−");
  const zoomIn = el("button", { type: "button", class: "cal-icon", "aria-label": "Zoom in", title: "Zoom in (+)", onclick: () => zoom(1) }, "+");
  const timelineControls = el("div", { class: "cal-tl-controls" },
    el("label", { class: "cal-muted" }, "Rows ", rowSelect),
    el("label", { class: "cal-muted" }, "Scale ", scaleSelect),
    el("div", { class: "cal-views", role: "group", "aria-label": "Zoom" }, zoomOut, zoomIn));
  const dialog = el("dialog", { class: "cal-dialog", onclick: (e) => e.target === dialog && dialog.close() });
  root.append(el("div", { class: "cal" },
    el("div", { class: "cal-toolbar" },
      el("div", { class: "cal-nav" },
        el("button", { type: "button", onclick: () => go(state.view, startOfDay(now())), title: "Today (t)" }, "Today"),
        el("button", { type: "button", class: "cal-icon", "aria-label": "Previous", title: "Previous (k)", onclick: () => move(-1) }, "‹"),
        el("button", { type: "button", class: "cal-icon", "aria-label": "Next", title: "Next (j)", onclick: () => move(1) }, "›"),
        title),
      clock.zone ? el("span", { class: "cal-muted cal-zone" }, `Times in ${clock.zone.replaceAll("_", " ")}`) : null,
      el("div", { class: "cal-views", role: "group", "aria-label": "View" }, viewButtons)),
    timelineControls,
    notes,
    el("div", { class: "cal-main" },
      el("details", { class: "cal-layers", open: matchMedia("(min-width: 48rem)").matches },
        el("summary", {}, "Layers"), layerList),
      body),
    dialog));

  function go(view, anchor) {
    location.replace(writeHash({ view, anchor, scale: state.scale, rows: state.rows }));
    if (view !== state.view) scrolled = false;
    // In the middle: now for today, else the day.
    if (view === "timeline" && !focus) focus = { at: isoDate(anchor) === isoDate(now()) ? now() : anchor, x: null };
    state.view = view;
    state.anchor = anchor;
    load();
  }
  // move moves a view a length on: a timeline scrolls what its box shows,
  // so back and on again is where it was; near an end it loads more.
  const move = (by) => {
    const box = state.view === "timeline" && body.querySelector(".cal-tl");
    if (!box) return go(state.view, step(state.view, state.anchor, by));
    const left = box.scrollLeft + by * trackWidth();
    if (left >= 0 && left <= box.scrollWidth - box.clientWidth) {
      box.scrollLeft = left;
      return;
    }
    // Past the days loaded: load around where it goes.
    focus = { at: momentAt(left + trackWidth() / 2), x: null };
    window_ = null;
    go("timeline", startOfDay(focus.at));
  };

  addEventListener("hashchange", () => {
    const h = readHash(location.hash);
    if (location.hash !== writeHash(state)) {
      state.scale = h.scale;
      state.rows = h.rows;
      go(h.view, h.anchor);
    }
  });
  const keys = {
    t: () => { focus = null; go(state.view, startOfDay(now())); }, j: () => move(1), k: () => move(-1),
    m: () => go("month", state.anchor), w: () => go("week", state.anchor), l: () => go("timeline", state.anchor), a: () => go("agenda", state.anchor),
    "+": () => zoom(1), "=": () => zoom(1), "-": () => zoom(-1),
  };
  for (const [key, f] of Object.entries(keys)) opts.keymap?.set(key, f);

  async function api(path, init) {
    const r = await opts.fetch(path, { ...init, headers: { Accept: "application/json", ...(init?.body ? { "Content-Type": "application/json" } : {}) } });
    const b = await r.json().catch(() => ({}));
    if (!r.ok) throw Object.assign(new Error(b?.error?.message ?? `HTTP ${r.status}`), { status: r.status });
    return b;
  }

  // trackWidth is how wide a timeline's days are in its box, past the row
  // names.
  function trackWidth() {
    const box = body.querySelector(".cal-tl");
    const label = box?.querySelector(".cal-tl-label")?.offsetWidth ?? 176;
    return Math.max((box?.clientWidth ?? body.clientWidth) - label, 200);
  }

  // shown answers the days a view loads: a timeline's window, kept while
  // it is the one asked for, so a resize does not lose what is loading.
  function shown() {
    if (state.view !== "timeline") return range(state.view, state.anchor);
    const w = timelineWindow(state.anchor, SCALES[state.scale], trackWidth());
    if (!window_ || window_.anchor !== +state.anchor || window_.scale !== state.scale) window_ = { anchor: +state.anchor, scale: state.scale, range: w };
    return window_.range;
  }

  async function load() {
    const mine = ++seq;
    const [from, to] = shown();
    const q = new URLSearchParams({ from: rfc3339(from), to: rfc3339(to) });
    if (opts.entity) q.set("entity", opts.entity);
    state.loading = true;
    draw();
    try {
      const [data, prefs] = await Promise.all([api(`/events?${q}`), state.choices ? null : api("/prefs").catch(() => ({ layers: {} }))]);
      if (mine !== seq) return;
      if (prefs) state.choices = prefs.layers ?? {};
      let days = 0;
      for (let d = from; d < to; d = addDays(d, 1)) days++;
      state.data = { ...data, events: data.events.map(prepare).filter(Boolean), from, to, days };
      state.error = null;
    } catch (err) {
      if (mine !== seq) return;
      state.error = err;
    }
    state.loading = false;
    draw();
  }

  async function toggle(layer, on) {
    layer.on = on;
    state.choices = { ...state.choices, [layer.id]: on };
    draw();
    if (!state.canSave) return;
    try {
      await api("/prefs", { method: "PUT", body: JSON.stringify({ layers: state.choices }) });
    } catch (err) {
      if (err.status === 403) state.canSave = false; // guests keep choices for the visit
      else notes.append(el("p", { class: "cal-note warn" }, `Couldn't save your choice: ${err.message}`));
    }
  }

  function draw() {
    root.querySelector(".cal").toggleAttribute("aria-busy", state.loading);
    for (const b of viewButtons) b.setAttribute("aria-pressed", String(b.dataset.view === state.view));
    rowSelect.value = state.rows;
    scaleSelect.value = state.scale;
    zoomOut.disabled = zoomed(state.scale, -1) === state.scale;
    zoomIn.disabled = zoomed(state.scale, 1) === state.scale;
    timelineControls.hidden = state.view !== "timeline";
    title.textContent = heading();
    drawNotes();
    const d = state.data;
    if (!d) {
      body.replaceChildren(state.loading ? el("p", { class: "cal-muted" }, "Loading…") : "");
      return;
    }
    drawLayers(d.layers);
    const on = new Map(d.layers.filter((l) => l.on).map((l) => [l.id, l]));
    const evs = d.events.filter((e) => on.has(e.layer));
    const [from, to] = shown();
    if (+from !== +d.from || +to !== +d.to) return; // the range is loading: keep what is shown
    if (state.view === "month") body.replaceChildren(month(evs, on, from));
    else if (state.view === "week") body.replaceChildren(week(evs, on, from));
    else if (state.view === "timeline") {
      const left = body.querySelector(".cal-tl")?.scrollLeft;
      body.replaceChildren(timeline(evs, on, from, to));
      const box = body.querySelector(".cal-tl");
      if (!box) focus = null; // no rows
      else if (focus) {
        toFocus(box, focus, 40);
        focus = null;
      } else if (left != null) box.scrollLeft = left; // a layer toggled
      title.textContent = heading();
    }
    else body.replaceChildren(agenda(evs, on, from, to));
    if (state.view === "week" && !scrolled) toMorning(40);
  }

  // toMorning opens a week's hours at START_HOUR, once its box scrolls:
  // the styles may still be loading.
  function toMorning(tries) {
    const scroller = body.querySelector(".cal-scroll");
    if (!scroller || scrolled) return;
    if (scroller.scrollHeight > scroller.clientHeight) {
      scroller.scrollTop = (scroller.scrollHeight / 24) * START_HOUR;
      scrolled = true;
    } else if (tries > 0) setTimeout(() => toMorning(tries - 1), 50);
  }

  // toFocus scrolls a timeline's box so that f.at is f.x pixels from its
  // left edge, the middle when not given, once the box scrolls: the styles
  // may still be loading.
  function toFocus(box, f, tries) {
    if (!box.isConnected) return;
    if (box.scrollWidth <= box.clientWidth && tries > 0) return setTimeout(() => toFocus(box, f, tries - 1), 50);
    const x = f.x ?? trackWidth() / 2;
    box.scrollLeft = position(f.at, state.data.from, state.data.days) * box.querySelector(".cal-tl-scale").offsetWidth - x;
    title.textContent = heading();
  }

  // visible answers what a timeline's box shows: the moment in its middle,
  // its first and last day, and how many days it is wide.
  function visible() {
    const days = trackWidth() / SCALES[state.scale];
    const box = body.querySelector(".cal-tl");
    const track = box?.querySelector(".cal-tl-scale");
    if (state.view !== "timeline" || !box || !track || !state.data?.days) {
      const half = (days / 2) * DAY_MS;
      return { at: state.anchor, first: new Date(+state.anchor - half), last: new Date(+state.anchor + half), days };
    }
    const at = momentAt;
    return { at: at(box.scrollLeft + trackWidth() / 2), first: at(box.scrollLeft), last: at(box.scrollLeft + trackWidth() - 1), days: trackWidth() / dayPx() };
  }

  // dayPx is how wide a timeline's day is drawn: its scale's, or more where
  // its days are fewer than its box is wide.
  function dayPx() {
    const track = body.querySelector(".cal-tl .cal-tl-scale");
    return track && state.data?.days ? track.offsetWidth / state.data.days : SCALES[state.scale];
  }

  // momentAt answers the moment x pixels into a timeline's days, past
  // its ends too.
  function momentAt(x) {
    const n = x / dayPx();
    const d = addDays(state.data.from, Math.floor(n));
    return new Date(+d + (n - Math.floor(n)) * (addDays(d, 1) - d));
  }

  // keep keeps the moment in a timeline's middle there once it is drawn
  // again.
  function keep() {
    if (state.view === "timeline") focus = { at: visible().at, x: null };
  }

  // zoom zooms a timeline in (1) or out (-1), or to the scale to, keeping the moment at x, the
  // middle when not given, where it is.
  function zoom(by, x, to) {
    if (state.view !== "timeline") return;
    const next = to ?? zoomed(state.scale, by);
    if (next === state.scale) return;
    const box = body.querySelector(".cal-tl");
    const track = box?.querySelector(".cal-tl-scale");
    let at = visible().at;
    if (x != null && track && state.data?.days) at = momentAt(box.scrollLeft + x);
    state.scale = next;
    focus = { at, x: x ?? null };
    go("timeline", startOfDay(at));
  }

  // scrolledTimeline follows a timeline's box as it scrolls: the heading
  // and the address say what is in view, and near either end it loads the
  // days around what is in view.
  let edgeTimer = 0;
  function scrolledTimeline() {
    const box = body.querySelector(".cal-tl");
    if (!box || !state.data) return;
    const v = visible();
    title.textContent = heading();
    const day = startOfDay(v.at);
    if (isoDate(day) !== isoDate(state.anchor)) {
      state.anchor = day;
      window_ = { ...window_, anchor: +day }; // the same days loaded
      location.replace(writeHash(state));
    }
    clearTimeout(edgeTimer);
    const near = box.scrollLeft < trackWidth() * 0.5 || box.scrollLeft > box.scrollWidth - box.clientWidth - trackWidth() * 0.5;
    const atEnd = (box.scrollLeft < 1 && v.first <= state.data.from) || v.last >= addDays(state.data.to, -1);
    if (near || atEnd) {
      edgeTimer = setTimeout(() => {
        focus = { at: visible().at, x: null };
        window_ = null;
        load();
      }, 200);
    }
  }

  function heading() {
    if (state.view === "timeline") {
      const v = visible();
      return rangeFmt.formatRange(v.first, v.last);
    }
    return headingOf(state.view, state.anchor);
  }

  function drawNotes() {
    const out = [];
    if (state.error) {
      out.push(el("p", { class: "cal-note danger" }, `Couldn't load the calendar: ${state.error.message}. `,
        el("button", { type: "button", onclick: load }, "Try again")));
    }
    const d = state.data;
    for (const u of d?.unavailable ?? []) out.push(el("p", { class: "cal-note warn" }, `${u.sourceTitle} isn't responding, so its events are missing: ${u.message}`));
    if (d && !d.complete && !d.unavailable?.length) out.push(el("p", { class: "cal-note warn" }, "Some sources are still loading, so events may be missing. Reload in a moment."));
    notes.replaceChildren(...out);
  }

  function drawLayers(layers) {
    if (!layers.length) {
      layerList.replaceChildren(el("li", { class: "cal-muted" }, opts.entity ? "Nothing is scheduled about this." : "No layers yet. Add schedules to the catalog or install a calendar source."));
      return;
    }
    // The same layers again: only their state changes, so the list is
    // kept, and the focus with it, as a keyboard user toggles them.
    const shown = [...layerList.querySelectorAll("input")];
    if (shown.length === layers.length && shown.every((input, i) => input.dataset.layer === layers[i].id)) {
      shown.forEach((input, i) => { input.checked = layers[i].on; });
      return;
    }
    const item = (l) => el("li", {},
      el("label", { title: l.description || null },
        // The checkbox is drawn in the layer's colour, as its key.
        el("input", { type: "checkbox", class: colorClass(l.color), checked: l.on, "data-layer": l.id, onchange: (e) => toggle(state.data.layers.find((x) => x.id === l.id), e.target.checked) }),
        el("span", { class: "cal-layer-name" }, l.title)));
    // Layers come source by source; with more than one source, each is
    // headed by its name.
    const groups = Map.groupBy(layers, (l) => l.source);
    if (groups.size === 1) {
      layerList.replaceChildren(...layers.map(item));
      return;
    }
    layerList.replaceChildren(...[...groups.values()].map((ls) => el("li", { class: "cal-layer-group" },
      el("span", { class: "cal-layer-source", "aria-hidden": "true" }, ls[0].sourceTitle),
      el("ul", { "aria-label": ls[0].sourceTitle }, ...ls.map(item)))));
  }

  function chip(ev, layer, { day, time = true } = {}) {
    const cont = day && startOfDay(ev.s) < day;
    return el("button", { type: "button", class: `cal-ev ${colorClass(layer.color)}${ev.long ? " long" : ""}`, title: `${ev.title} · ${when(ev)}`, onclick: () => details(ev, layer) },
      !ev.long && time && !cont ? el("span", { class: "cal-time" }, timeFmt.format(ev.s)) : null,
      el("span", { class: "cal-ev-title" }, cont ? `↳ ${ev.title}` : ev.title));
  }

  function byDay(evs, from, to) {
    const m = new Map();
    for (let d = from; d < to; d = addDays(d, 1)) m.set(isoDate(d), []);
    for (const ev of evs) for (const d of days(ev)) m.get(isoDate(d))?.push(ev);
    for (const list of m.values()) list.sort((a, b) => b.long - a.long || a.s - b.s || a.t - b.t);
    return m;
  }

  function weekdays(from) {
    return Array.from({ length: 7 }, (_, i) => el("div", { class: "cal-wd" }, weekdayFmt.format(addDays(from, i))));
  }

  function month(evs, on, from) {
    const today = isoDate(now());
    const per = byDay(evs, from, addDays(from, 42));
    const cells = [];
    for (let i = 0; i < 42; i++) {
      const d = addDays(from, i);
      const list = per.get(isoDate(d));
      const shown = list.length > MAX_PER_DAY + 1 ? list.slice(0, MAX_PER_DAY) : list;
      cells.push(el("div", { class: `cal-day${d.getUTCMonth() !== state.anchor.getUTCMonth() ? " out" : ""}${isoDate(d) === today ? " today" : ""}` },
        el("button", { type: "button", class: "cal-date", "aria-label": `${longDayFmt.format(d)}, open its week`, onclick: () => go("week", d) }, String(d.getUTCDate())),
        shown.map((ev) => chip(ev, on.get(ev.layer), { day: d })),
        list.length > shown.length ? el("button", { type: "button", class: "cal-more", onclick: () => go("week", d) }, `${list.length - shown.length} more`) : null));
    }
    return el("div", { class: "cal-month" }, weekdays(from), cells);
  }

  function week(evs, on, from) {
    const today = isoDate(now());
    const to = addDays(from, 7);
    const allDay = byDay(evs.filter((e) => e.long), from, to);
    const head = [el("div", { class: "cal-gutter" })];
    const top = [el("div", { class: "cal-gutter cal-muted" }, "All day")];
    const cols = [el("div", { class: "cal-hours" }, Array.from({ length: 24 }, (_, h) =>
      el("div", { class: "cal-hour" }, h ? timeFmt.format(ymd(2000, 0, 1, h)) : "")))];
    for (let i = 0; i < 7; i++) {
      const d = addDays(from, i);
      const end = addDays(d, 1);
      const isToday = isoDate(d) === today;
      head.push(el("div", { class: `cal-wd${isToday ? " today" : ""}` }, dayFmt.format(d)));
      top.push(el("div", { class: "cal-allday" }, allDay.get(isoDate(d)).map((ev) => chip(ev, on.get(ev.layer), { day: d }))));
      const segs = lanes(evs.filter((e) => !e.long && e.s < end && e.t > d)
        .map((ev) => ({ ev, s: Math.max(ev.s, d), t: Math.min(ev.t, end) })));
      const col = el("div", { class: `cal-col${isToday ? " today" : ""}` }, segs.map((x) => {
        const c = chip(x.ev, on.get(x.ev.layer));
        c.style.setProperty("top", `${((x.s - d) / (end - d)) * 100}%`);
        c.style.setProperty("height", `${((x.t - x.s) / (end - d)) * 100}%`);
        c.style.setProperty("left", `${(x.lane / x.lanes) * 100}%`);
        c.style.setProperty("width", `${100 / x.lanes}%`);
        return c;
      }));
      if (isToday) {
        const at = now();
        const line = el("div", { class: "cal-now", "aria-hidden": "true" });
        line.style.setProperty("top", `${((at - d) / (end - d)) * 100}%`);
        col.append(line);
      }
      cols.push(col);
    }
    return el("div", { class: "cal-week" },
      el("div", { class: "cal-week-head" }, head),
      el("div", { class: "cal-week-head" }, top),
      el("div", { class: "cal-scroll" }, el("div", { class: "cal-week-grid" }, cols)));
  }

  function agenda(evs, on, from, to) {
    const per = byDay(evs, from, to);
    const out = [];
    for (const [iso, list] of per) {
      if (!list.length) continue;
      const d = parseDate(iso);
      out.push(el("section", { class: "cal-agenda-day" },
        el("h3", {}, longDayFmt.format(d)),
        el("ul", {}, list.map((ev) => {
          const layer = on.get(ev.layer);
          const cont = startOfDay(ev.s) < d;
          const time = ev.allDay ? "All day" : ev.long || cont || ev.t > addDays(d, 1) ? when(ev) : hours(ev.s, ev.t);
          return el("li", {},
            el("span", { class: "cal-agenda-time cal-muted" }, time),
            el("button", { type: "button", class: `cal-agenda-ev ${colorClass(layer.color)}`, onclick: () => details(ev, layer) },
              el("span", { class: `cal-swatch ${colorClass(layer.color)}` }),
              el("span", {}, ev.title),
              el("small", { class: "cal-muted" }, ` ${layer.title}`)));
        }))));
    }
    return out.length ? el("div", { class: "cal-agenda" }, out) : el("p", { class: "cal-muted cal-empty" }, `Nothing in these ${AGENDA_DAYS} days.`);
  }

  // timeline draws a row for each layer, owner or entity (state.rows), and
  // its events as bars across the days, overlapping ones stacked in lanes.
  // Each row is a group of buttons in the order of their starts, so a
  // keyboard or a screen reader goes through them as a list.
  function timeline(evs, on, from, to) {
    let n = 0;
    for (let d = from; d < to; d = addDays(d, 1)) n++;
    const pct = (t) => `${(Math.min(Math.max(position(t, from, n), 0), 1) * 100).toFixed(3)}%`;
    const today = isoDate(now());
    const rows = rowsOf(evs, on, state.rows);
    if (!rows.length) return el("p", { class: "cal-muted cal-empty" }, "Nothing in these days.");
    const sc = marks(state.scale);
    const place = (node, s, t) => {
      node.style.setProperty("left", pct(s));
      node.style.setProperty("width", `calc(${pct(t > to ? to : t)} - ${pct(s < from ? from : s)})`);
      return node;
    };

    // The scale, two bands: the days over their hours when zoomed in, else
    // the months over the days by name, their dates or the weeks. A month's
    // or day's name keeps beside the row names while any of it is in view.
    const top = [];
    const ticks = [];
    const cols = [];
    if (sc === "hours") {
      const every = 6;
      for (let i = 0; i < n; i++) {
        const d = addDays(from, i);
        top.push(place(el("span", { class: `cal-tl-month${isoDate(d) === today ? " today" : ""}` }, el("span", {}, dayFmt.format(d))), d, addDays(d, 1)));
        for (let h = 0; h < 24; h += every) {
          const at = ymd(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate(), h);
          ticks.push(place(el("span", { class: "cal-tl-tick" }, hourFmt.format(at)), at, ymd(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate(), h + every)));
        }
      }
    } else {
      for (let m = ymd(from.getUTCFullYear(), from.getUTCMonth(), 1); m < to; m = ymd(m.getUTCFullYear(), m.getUTCMonth() + 1, 1)) {
        top.push(place(el("span", { class: "cal-tl-month" }, el("span", {}, monthFmt.format(m))), m < from ? from : m, ymd(m.getUTCFullYear(), m.getUTCMonth() + 1, 1)));
      }
      for (let i = 0; i < n; i++) {
        const d = addDays(from, i);
        if (sc === "weeks" && isoDate(d) !== isoDate(startOfWeek(d))) continue;
        const text = sc === "days" ? `${weekdayFmt.format(d)} ${d.getUTCDate()}` : String(d.getUTCDate());
        ticks.push(place(el("span", { class: `cal-tl-tick${isoDate(d) === today ? " today" : ""}`, title: longDayFmt.format(d) }, text), d, addDays(d, sc === "weeks" ? 7 : 1)));
      }
    }
    for (let i = 0; i < n; i++) {
      const d = addDays(from, i);
      const weekend = d.getUTCDay() === 0 || d.getUTCDay() === 6;
      cols.push(el("div", { class: `cal-tl-day${weekend ? " weekend" : ""}${isoDate(d) === today ? " today" : ""}${d.getUTCDate() === 1 ? " first" : ""}` }));
    }
    const at = now();
    const nowLine = at >= from && at < to ? el("div", { class: "cal-now", "aria-hidden": "true" }) : null;
    nowLine?.style.setProperty("left", pct(at));

    const label = (row) => {
      if (row.layer) return el("span", { class: "cal-tl-name" }, el("span", { class: `cal-swatch ${colorClass(row.layer.color)}` }), row.layer.title);
      if (!row.ref) return el("span", { class: "cal-tl-name cal-muted" }, state.rows === "owner" ? "No owner" : "Not about an entity");
      return el("span", { class: "cal-tl-name" }, link(opts.entityPath(row.ref), refName(row.ref)));
    };
    const rowEls = rows.map((row) => {
      // A title stays in its bar, cut short where the bar is; it is whole in
      // the bar's tooltip and details, and zooming in widens the days.
    // A bar is at least MIN_BAR_PX wide to be seen and clicked; the lanes
    // count that width, so a short bar never covers the next.
    const segs = lanes(row.events.map((ev) => {
      const s = ev.s < from ? from : ev.s;
      const t = ev.t > to ? to : ev.t;
      const least = new Date(+s + (MIN_BAR_PX / SCALES[state.scale]) * DAY_MS);
      return { ev, s, t, end: t, until: least > t ? least : t };
    }).map((x) => ({ ...x, t: x.until })));
      const lanesUsed = Math.max(...segs.map((x) => x.lane)) + 1;
      const name = row.layer?.title ?? (row.ref ? refName(row.ref) : state.rows === "owner" ? "No owner" : "Not about an entity");
      const track = el("div", { class: "cal-tl-track", role: "group", "aria-label": name }, segs.map((x) => {
        const layer = on.get(x.ev.layer);
        const b = el("button", { type: "button", class: `cal-ev cal-tl-bar ${colorClass(layer.color)}${x.ev.s < from ? " cut-start" : ""}${x.ev.t > to ? " cut-end" : ""}`,
          title: `${x.ev.title} · ${when(x.ev)} · ${layer.title}`, "aria-label": `${x.ev.title}, ${when(x.ev)}, ${layer.title}`, onclick: () => details(x.ev, layer) },
          el("span", { class: "cal-ev-title" }, x.ev.title));
        b.style.setProperty("left", pct(x.s));
        b.style.setProperty("width", `max(calc(${pct(x.end)} - ${pct(x.s)}), ${MIN_BAR_PX}px)`);
        b.style.setProperty("top", `calc(${x.lane} * var(--cal-lane))`);
        return b;
      }));
      track.style.setProperty("--lanes", lanesUsed);
      return el("div", { class: "cal-tl-row" }, el("div", { class: "cal-tl-label" }, label(row)), track);
    });
    const grid = el("div", { class: `cal-tl-grid scale-${sc}` },
      el("div", { class: "cal-tl-cols", "aria-hidden": "true" }, cols, nowLine),
      el("div", { class: "cal-tl-row cal-tl-head" },
        el("div", { class: "cal-tl-label cal-muted" }, ROWS[state.rows]),
        el("div", { class: "cal-tl-scale", "aria-hidden": "true" }, el("div", { class: "cal-tl-months" }, top), el("div", { class: "cal-tl-ticks" }, ticks))),
      rowEls);
    grid.style.setProperty("--days", n);
    grid.style.setProperty("--day", `${SCALES[state.scale]}px`);
    const box = el("div", { class: "cal-tl", onscroll: () => requestAnimationFrame(scrolledTimeline) }, grid);
    // Ctrl or ⌘ and the wheel, or a trackpad's pinch, zooms at the pointer.
    let wheel = 0;
    let lastZoom = 0;
    box.addEventListener("wheel", (e) => {
      if (!e.ctrlKey && !e.metaKey) return;
      e.preventDefault();
      wheel += e.deltaY;
      if (Math.abs(wheel) < 40 || Date.now() - lastZoom < 200) return;
      const label = box.querySelector(".cal-tl-label")?.offsetWidth ?? 0;
      zoom(wheel < 0 ? 1 : -1, e.clientX - box.getBoundingClientRect().left - label);
      wheel = 0;
      lastZoom = Date.now();
    }, { passive: false });
    return box;
  }

  // link is an anchor to a page of the site, opened by opts.go when given.
  function link(path, text) {
    return el("a", { href: opts.href ? opts.href(path) : path, onclick: opts.go ? (e) => { e.preventDefault(); dialog.close(); opts.go(path); } : null }, text);
  }

  function details(ev, layer) {
    const links = [
      ev.entity && ev.entity !== opts.entity ? link(opts.entityPath(ev.entity), `About ${refName(ev.entity)}`) : null,
      ev.link ? link(ev.link, "Open") : null,
    ].filter(Boolean);
    // el, not replaceChildren, drops what is left out: replaceChildren
    // would write null as text.
    dialog.replaceChildren(...el("div", {},
      el("div", { class: "cal-dialog-head" },
        el("h2", {}, ev.title),
        el("button", { type: "button", class: "cal-icon", "aria-label": "Close", onclick: () => dialog.close() }, "×")),
      el("p", {}, when(ev)),
      el("p", { class: "cal-dialog-layer" }, el("span", { class: `cal-swatch ${colorClass(layer.color)}` }), layer.title),
      ev.description ? el("p", { class: "cal-description" }, ev.description) : null,
      links.length ? el("p", { class: "cal-dialog-links" }, links) : null).childNodes);
    dialog.showModal();
  }

  go(state.view, state.anchor); // writes the fragment as read, defaults filled in
}
