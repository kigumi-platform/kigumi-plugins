// The calendar the plugin's page and the catalog's Calendar tab show: a
// month, a week with its hours, or the coming days as a list, of the events
// of every layer the viewer has on, in the browser's time zone. The viewer
// turns layers on and off beside it; their choices are kept on the server
// (PUT /prefs), or for the visit only when they keep none (guests). Where
// it is, the view and a date, is the fragment (#week/2027-01-11), so it can
// be linked to and the tab keeps it with the page.

const VIEWS = { month: "Month", week: "Week", agenda: "Agenda" };
const AGENDA_DAYS = 30;
const MAX_PER_DAY = 3; // events a month's day shows before "more"
const START_HOUR = 7; // where a week's hours open
const DAY_MS = 86_400_000;
const COLORS = new Set(["blue", "green", "red", "orange", "yellow", "purple", "teal", "gray"]);

const timeFmt = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });
const dayFmt = new Intl.DateTimeFormat(undefined, { weekday: "short", day: "numeric", month: "short" });
const longDayFmt = new Intl.DateTimeFormat(undefined, { weekday: "long", day: "numeric", month: "long", year: "numeric" });
const monthFmt = new Intl.DateTimeFormat(undefined, { month: "long", year: "numeric" });
const rangeFmt = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", year: "numeric" });
const weekdayFmt = new Intl.DateTimeFormat(undefined, { weekday: "short" });
const whenFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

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

// Dates are local midnights.
export const startOfDay = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate());
export const addDays = (d, n) => new Date(d.getFullYear(), d.getMonth(), d.getDate() + n);
export const startOfWeek = (d) => addDays(startOfDay(d), -((d.getDay() - firstWeekday + 7) % 7));
const pad = (n) => String(n).padStart(2, "0");
export const isoDate = (d) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;

// parseDate reads YYYY-MM-DD as a local midnight, or null.
export function parseDate(s) {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s ?? "");
  if (!m) return null;
  const d = new Date(+m[1], +m[2] - 1, +m[3]);
  return isoDate(d) === s ? d : null;
}

// rfc3339 is d with the browser's offset at that time, as the API wants.
export function rfc3339(d) {
  const off = -d.getTimezoneOffset();
  const sign = off < 0 ? "-" : "+";
  const a = Math.abs(off);
  return `${isoDate(d)}T${pad(d.getHours())}:${pad(d.getMinutes())}:00${sign}${pad(Math.floor(a / 60))}:${pad(a % 60)}`;
}

// range answers the days a view of anchor shows, [from, to).
export function range(view, anchor) {
  switch (view) {
    case "month": {
      const from = startOfWeek(new Date(anchor.getFullYear(), anchor.getMonth(), 1));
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

// step moves anchor a view's length, by forward -1 or 1.
export function step(view, anchor, by) {
  switch (view) {
    case "month":
      return new Date(anchor.getFullYear(), anchor.getMonth() + by, 1);
    case "week":
      return addDays(anchor, 7 * by);
    default:
      return addDays(anchor, AGENDA_DAYS * by);
  }
}

// readHash reads #<view>/<date>; what is missing or wrong is today's month.
export function readHash(hash) {
  const [v, d] = (hash ?? "").replace(/^#/, "").split("/");
  return { view: Object.hasOwn(VIEWS, v) ? v : "month", anchor: parseDate(d) ?? startOfDay(new Date()) };
}

// prepare reads an event's times: whole days are local dates, the end not
// included; others instants. A timed event a day or longer is drawn with
// the whole days, as calendars do.
export function prepare(e) {
  const s = e.allDay ? parseDate(e.start) : new Date(e.start);
  const t = e.allDay ? parseDate(e.end) : new Date(e.end);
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
const refName = (ref) => ref.replace(/^[a-z.]+:default\//, "").replace(/^[a-z.]+:/, "");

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
  const state = { ...readHash(location.hash), data: null, error: null, loading: false, choices: null, canSave: true };
  let seq = 0;
  let scrolled = false;

  const body = el("div", { class: "cal-body" });
  const notes = el("div", { class: "cal-notes", role: "status" });
  const layerList = el("ul", { class: "cal-layer-list" });
  const title = el("h2", { class: "cal-title", "aria-live": "polite" });
  const viewButtons = Object.entries(VIEWS).map(([v, label]) =>
    el("button", { type: "button", "data-view": v, onclick: () => go(v, state.anchor) }, label));
  const dialog = el("dialog", { class: "cal-dialog", onclick: (e) => e.target === dialog && dialog.close() });
  root.append(el("div", { class: "cal" },
    el("div", { class: "cal-toolbar" },
      el("div", { class: "cal-nav" },
        el("button", { type: "button", onclick: () => go(state.view, startOfDay(new Date())), title: "Today (t)" }, "Today"),
        el("button", { type: "button", class: "cal-icon", "aria-label": "Previous", title: "Previous (k)", onclick: () => move(-1) }, "‹"),
        el("button", { type: "button", class: "cal-icon", "aria-label": "Next", title: "Next (j)", onclick: () => move(1) }, "›"),
        title),
      el("div", { class: "cal-views", role: "group", "aria-label": "View" }, viewButtons)),
    notes,
    el("div", { class: "cal-main" },
      el("details", { class: "cal-layers", open: matchMedia("(min-width: 48rem)").matches },
        el("summary", {}, "Layers"), layerList),
      body),
    dialog));

  function go(view, anchor) {
    location.replace(`#${view}/${isoDate(anchor)}`);
    if (view !== state.view) scrolled = false;
    state.view = view;
    state.anchor = anchor;
    load();
  }
  const move = (by) => go(state.view, step(state.view, state.anchor, by));

  addEventListener("hashchange", () => {
    const h = readHash(location.hash);
    if (h.view !== state.view || isoDate(h.anchor) !== isoDate(state.anchor)) go(h.view, h.anchor);
  });
  const keys = { t: () => go(state.view, startOfDay(new Date())), j: () => move(1), k: () => move(-1), m: () => go("month", state.anchor), w: () => go("week", state.anchor), a: () => go("agenda", state.anchor) };
  for (const [key, f] of Object.entries(keys)) opts.keymap?.set(key, f);

  async function api(path, init) {
    const r = await opts.fetch(path, { ...init, headers: { Accept: "application/json", ...(init?.body ? { "Content-Type": "application/json" } : {}) } });
    const b = await r.json().catch(() => ({}));
    if (!r.ok) throw Object.assign(new Error(b?.error?.message ?? `HTTP ${r.status}`), { status: r.status });
    return b;
  }

  async function load() {
    const mine = ++seq;
    const [from, to] = range(state.view, state.anchor);
    const q = new URLSearchParams({ from: rfc3339(from), to: rfc3339(to) });
    if (opts.entity) q.set("entity", opts.entity);
    state.loading = true;
    draw();
    try {
      const [data, prefs] = await Promise.all([api(`/events?${q}`), state.choices ? null : api("/prefs").catch(() => ({ layers: {} }))]);
      if (mine !== seq) return;
      if (prefs) state.choices = prefs.layers ?? {};
      state.data = { ...data, events: data.events.map(prepare).filter(Boolean), from, to };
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
      else notes.append(el("p", { class: "cal-note warn" }, `Your choice could not be saved (${err.message}).`));
    }
  }

  function draw() {
    root.querySelector(".cal").toggleAttribute("aria-busy", state.loading);
    for (const b of viewButtons) b.setAttribute("aria-pressed", String(b.dataset.view === state.view));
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
    const [from, to] = range(state.view, state.anchor);
    if (+from !== +d.from || +to !== +d.to) return; // the range is loading: keep what is shown
    if (state.view === "month") body.replaceChildren(month(evs, on, from));
    else if (state.view === "week") body.replaceChildren(week(evs, on, from));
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

  function heading() {
    const [from, to] = range(state.view, state.anchor);
    if (state.view === "month") return monthFmt.format(state.anchor);
    return rangeFmt.formatRange(from, addDays(to, -1));
  }

  function drawNotes() {
    const out = [];
    if (state.error) {
      out.push(el("p", { class: "cal-note danger" }, `The calendar could not be loaded (${state.error.message}). `,
        el("button", { type: "button", onclick: load }, "Try again")));
    }
    const d = state.data;
    for (const u of d?.unavailable ?? []) out.push(el("p", { class: "cal-note warn" }, `${u.sourceTitle} could not answer, so its events are missing: ${u.message}`));
    if (d && !d.complete && !d.unavailable?.length) out.push(el("p", { class: "cal-note warn" }, "Some sources are still loading, so events may be missing. Reload in a moment."));
    notes.replaceChildren(...out);
  }

  function drawLayers(layers) {
    if (!layers.length) {
      layerList.replaceChildren(el("li", { class: "cal-muted" }, opts.entity ? "Nothing is scheduled about this." : "No layers yet. Schedules in the catalog and calendar sources add them."));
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
    const today = isoDate(new Date());
    const per = byDay(evs, from, addDays(from, 42));
    const cells = [];
    for (let i = 0; i < 42; i++) {
      const d = addDays(from, i);
      const list = per.get(isoDate(d));
      const shown = list.length > MAX_PER_DAY + 1 ? list.slice(0, MAX_PER_DAY) : list;
      cells.push(el("div", { class: `cal-day${d.getMonth() !== state.anchor.getMonth() ? " out" : ""}${isoDate(d) === today ? " today" : ""}` },
        el("button", { type: "button", class: "cal-date", "aria-label": `${longDayFmt.format(d)}, open its week`, onclick: () => go("week", d) }, String(d.getDate())),
        shown.map((ev) => chip(ev, on.get(ev.layer), { day: d })),
        list.length > shown.length ? el("button", { type: "button", class: "cal-more", onclick: () => go("week", d) }, `${list.length - shown.length} more`) : null));
    }
    return el("div", { class: "cal-month" }, weekdays(from), cells);
  }

  function week(evs, on, from) {
    const today = isoDate(new Date());
    const to = addDays(from, 7);
    const allDay = byDay(evs.filter((e) => e.long), from, to);
    const head = [el("div", { class: "cal-gutter" })];
    const top = [el("div", { class: "cal-gutter cal-muted" }, "All day")];
    const cols = [el("div", { class: "cal-hours" }, Array.from({ length: 24 }, (_, h) =>
      el("div", { class: "cal-hour" }, h ? timeFmt.format(new Date(2000, 0, 1, h)) : "")))];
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
        const now = new Date();
        const line = el("div", { class: "cal-now", "aria-hidden": "true" });
        line.style.setProperty("top", `${((now - d) / (end - d)) * 100}%`);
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

  load();
}
