// The End of life page: how long the software of everything the person can
// read is supported. What is chosen is in the address, so any view is a link.

import { shareBar, standOut } from "/_kigumi/ui/bar.js";
import { lineChart } from "/_kigumi/ui/chart.js";
import { pager, SIZES } from "/_kigumi/ui/pager.js";
import { redraw } from "/_kigumi/ui/redraw.js";
import { format } from "/_kigumi/ui/time.js";
import { badge, company, count, dayText, el, left, nameOf, number, STATES, title } from "./states.js";

await customElements.whenDefined("kigumi-shell");

const PREFIX = new URL(".", import.meta.url).pathname.replace(/\/assets\/$/, "");
const API = `/api${PREFIX}`;
const page = document.getElementById("page");
const actions = document.getElementById("actions");

const SIZE = 25;
const LINES = 3; // of an entity's software, in its row
const WAIT = 3000; // between looks while results are missing
const POLL = 60 * 1000;
const SHOW = { "": "Software", entities: "Services", unknown: "Not known", allowed: "Allowed longer", teams: "Teams" };
const LIST = ["state", "software", "release"]; // narrow the list to one thing
const FILTERS = ["owner", "within", "environment", "q"];
const KEEP = [...FILTERS, ...LIST, "show", "day", "limit"];

let timer = 0;
let asked = 0;

const query = () => new URLSearchParams(location.search);
const entityHref = (ref) => `/catalog/${ref.split(":")[0]}/${ref.slice(ref.indexOf(":") + 1)}`;
const named = (r) => r.title || nameOf(r.ref);

// to is the address with changes, from the list's first page.
function to(changes) {
  const q = query();
  q.delete("page");
  for (const [k, v] of Object.entries(changes)) v ? q.set(k, v) : q.delete(k);
  return `?${q}`;
}

function go(href) {
  if (href !== location.search) history.pushState(null, "", href === "?" ? location.pathname : href);
  return load();
}

// link goes to another view of the page, without loading the page again.
function link(href, attrs, ...children) {
  const a = el("a", { href, ...attrs }, ...children);
  a.addEventListener("click", (e) => {
    if (e.ctrlKey || e.metaKey || e.shiftKey || e.button) return;
    e.preventDefault();
    go(href);
  });
  return a;
}

// toList shows the list when most of it is below the screen.
function toList() {
  const list = document.getElementById("list");
  if (list?.getBoundingClientRect().top > innerHeight * 0.8) list.scrollIntoView({ behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
}

async function get(path) {
  const r = await fetch(`${API}${path}`, { headers: { Accept: "application/json" } });
  const d = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(d?.error?.message ?? `HTTP ${r.status}`);
  return d;
}

function summary(d) {
  const q = query();
  const parts = [];
  const items = [];
  for (const s of d.states) {
    if (!s.entities) continue;
    const [word, cls] = STATES[s.state];
    const share = `${Math.round((s.entities / d.entities) * 100)}%`;
    const only = (state) => to({ show: "entities", state, software: "", release: "" });
    parts.push({ at: s.state, word, cls, count: s.entities, pick: () => go(only(s.state)).then(toList) });
    const on = q.get("state") === s.state && q.get("show") === "entities";
    items.push(el("li", {}, link(only(on ? "" : s.state), { class: cls, "data-at": s.state, "data-keep": `state-${s.state}`, "aria-current": on && "true", title: on ? "Show every status in the list" : "Show only these in the list" },
      el("strong", {}, number(s.entities)), word, el("span", { class: "k-meta" }, share))));
  }
  const dates = { off: "Only your company's own dates", file: "Dates from a file", url: "Public dates" }[d.dates.source];
  return el("section", { class: "k-card", "aria-label": "Summary" },
    el("p", { class: "k-meta" }, count(d.entities, "service", "services"), " · ", dates, d.dates.checkedAt && d.dates.source !== "off" ? `, last checked ${format(d.dates.checkedAt)}` : ""),
    shareBar(parts, { large: true }), el("ul", { class: "k-counts" }, ...items));
}

function trend(d) {
  const head = el("h2", { class: "k-subhead" }, "Over time");
  if (d.trend.length < 2) return el("section", { class: "k-card" }, head, el("p", { class: "k-muted" }, "The first day is being counted. The chart starts tomorrow."));
  // One that is chosen has the chart, and its scale, to itself: beside many
  // supported ones a few that ended are a flat line.
  const q = query();
  const chosen = q.get("show") === "entities" && STATES[q.get("state")] ? q.get("state") : "";
  const shown = Object.entries(STATES).filter(([state]) => (chosen ? state === chosen : d.trend.some((p) => p[state])));
  return el("section", { class: "k-card" }, head, lineChart({
    label: "Services by status",
    points: d.trend,
    series: shown.map(([key, [name, cls]]) => ({ key, at: key, name, cls })),
  }));
}

function table(heads, rows) {
  return el("div", { class: "k-scroll" }, el("table", {}, el("thead", {}, el("tr", {}, ...heads.map(([text, cls]) => el("th", { class: cls }, text)))), el("tbody", {}, ...rows)));
}

function bySoftware(items) {
  return table([["Software"], ["Status"], ["Last day"], ["Move to", "k-wide-only"], ["Services", "k-num"], ["Teams", "k-wide-only"]], items.map((i) => el("tr", {},
    el("td", {}, link(to({ show: "entities", software: i.software, release: i.release, state: "" }), { title: "Show what runs it" }, title(i)), i.company ? el("br") : "", company(i)),
    el("td", {}, badge(i.state)),
    el("td", {}, i.until ? dayText(i.until) : "", i.until && left(i) ? el("br") : "", el("span", { class: "k-meta" }, left(i))),
    el("td", { class: "k-wide-only" }, i.moveTo ?? ""),
    el("td", { class: "k-num" }, number(i.entities)),
    el("td", { class: "k-wide-only" }, ...i.owners.flatMap((o, n) => [n ? ", " : "", link(to({ owner: o.ref }), { title: "Show only this team's" }, named(o))]),
      i.teams > i.owners.length ? ` and ${number(i.teams - i.owners.length)} more` : ""))));
}

function byEntity(items) {
  return table([["Service"], ["Status"], ["Software"], ["Move to", "k-wide-only"]], items.map((e) => {
    const lines = e.items.slice(0, LINES);
    const more = e.items.length - lines.length;
    return el("tr", {},
      el("td", {}, el("a", { href: entityHref(e.ref) }, named(e)), e.owner ? el("br") : "", e.owner ? el("span", { class: "k-meta" }, named(e.owner)) : ""),
      el("td", {}, badge(e.state)),
      el("td", {}, el("ul", { class: "k-lines" }, ...lines.map((i) => el("li", {}, title(i, true), " ", el("span", { class: "k-meta" }, i.until ? `${dayText(i.until)}, ${left(i).toLowerCase()}` : left(i) || STATES[i.state][0]))),
        more > 0 ? el("li", { class: "k-meta" }, `and ${number(more)} more`) : null,
        e.known ? null : el("li", { class: "k-meta" }, e.message),
        !e.running && e.items.length ? el("li", { class: "k-meta" }, "From its newest image. No deployment of it is known.") : null)),
      el("td", { class: "k-wide-only" }, el("ul", { class: "k-lines" }, ...lines.filter((i) => i.moveTo).map((i) => el("li", {}, `${i.title} ${i.moveTo}`)))));
  }));
}

// unknown lists what has no result, with the reason.
function unknown(items) {
  return table([["Service"], ["Team", "k-wide-only"], ["Why"]], items.map((e) => el("tr", {},
    el("td", {}, el("a", { href: entityHref(e.ref) }, named(e))),
    el("td", { class: "k-wide-only" }, e.owner ? link(to({ owner: e.owner.ref }), { title: "Show only this team's" }, named(e.owner)) : ""),
    el("td", {}, e.message))));
}

const EMPTY = {
  unknown: "The software of everything here is known.",
  allowed: "Your company allows nothing longer than its vendor supports it.",
};

const tabs = (now) => el("nav", { class: "k-tabs", "aria-label": "List" }, ...Object.entries(SHOW).map(([k, word]) =>
  link(to({ show: k, state: "", software: "", release: "", day: "" }), { "data-keep": `show-${k}`, "aria-current": k === now && "page" }, word)));

// teams is how each team stood when a day ended.
function teams(t) {
  const input = el("input", { type: "date", value: t.day, min: t.firstDay || t.day, max: new Date().toISOString().slice(0, 10), "data-keep": "day" });
  input.addEventListener("change", () => input.value && input.checkValidity() && go(to({ day: input.value })));
  const all = { entities: 0 };
  for (const x of t.teams) for (const k of ["entities", ...Object.keys(STATES)]) all[k] = (all[k] ?? 0) + x[k];
  // What needs work always has its column, the rest when a team has any.
  const states = Object.keys(STATES).filter((k) => ["ended", "endingSoon"].includes(k) || all[k]);
  const cls = (k) => (["ended", "endingSoon", "unknown"].includes(k) ? "k-num" : "k-num k-wide-only");
  const cells = (x, as) => [el("td", { class: "k-num" }, as(number(x.entities))), ...states.map((k) => el("td", { class: cls(k) }, x[k] ? as(number(x[k])) : ""))];
  return el("section", { id: "list" }, tabs("teams"),
    el("div", { class: "k-toolbar k-small" }, el("label", { class: "k-beside" }, "On ", input)),
    t.teams.length ? table([["Team"], ["Services", "k-num"], ...states.map((k) => [STATES[k][0], cls(k)])],
      [...t.teams.map((x) => el("tr", {}, el("td", {}, x.owner ? link(to({ owner: x.owner.ref }), { title: "Show only this team's" }, named(x.owner)) : "No owner"), ...cells(x, (v) => v))),
        t.teams.length > 1 ? el("tr", {}, el("th", { scope: "row" }, "All"), ...cells(all, (v) => el("strong", {}, v))) : ""])
      : el("p", { class: "k-muted" }, "Nothing was counted by that day."),
    el("p", { class: "k-meta" }, "Each day is as it ended in UTC, for the services that are still there."));
}

function list(d) {
  const { show, items, total } = d.list;
  const q = query();
  const narrowed = [];
  if (q.get("state")) narrowed.push(STATES[q.get("state")]?.[0] ?? q.get("state"));
  if (q.get("software")) narrowed.push(items[0]?.items?.[0] && !q.get("release") ? items[0].items[0].title : items[0]?.items?.[0] ? title(items[0].items[0]) : `${q.get("software")} ${q.get("release") ?? ""}`.trim());
  const head = narrowed.length ? el("div", { class: "k-toolbar" }, ...narrowed.map((t) => el("span", { class: "k-badge" }, t)), link(to(Object.fromEntries(LIST.map((k) => [k, ""]))), { class: "k-meta" }, "Show all")) : null;
  const size = sizeOf(q);
  const at = Math.max(1, Number(q.get("page")) || 1);
  return el("section", { id: "list" }, tabs(show === "software" ? "" : show), head,
    items.length ? (({ entities: byEntity, unknown })[show] ?? bySoftware)(items)
      : el("p", { class: "k-muted" }, narrowed.length ? "Nothing matches these filters." : EMPTY[show] ?? "No software with a support date was found."),
    total > SIZES[0] ? pager({
      page: at, pages: Math.ceil(total / size), start: (at - 1) * size, count: items.length, total, size, label: "Pages of the list",
      on: {
        page: (p) => go(pageHref(p)).then(() => document.getElementById("list")?.scrollIntoView({ block: "start" })),
        size: (n) => go(to({ limit: n === SIZE ? "" : String(n) })),
      },
    }) : null);
}

const sizeOf = (q) => (SIZES.includes(Number(q.get("limit"))) ? Number(q.get("limit")) : SIZE);

function pageHref(p) {
  const q = query();
  p > 1 ? q.set("page", String(p)) : q.delete("page");
  return `?${q}`;
}

// ---- filters ----

standOut(page);

const form = el("form", { class: "k-toolbar k-fields k-small", role: "search" });
let drawnFor = null;

// filters draws the form when what it holds isn't what the address says, so
// that typing in it isn't disturbed.
function filters(d) {
  const q = query();
  const byTeam = q.get("show") === "teams";
  const key = JSON.stringify([d.environments, byTeam, ...FILTERS.map((k) => q.get(k))]);
  if (key === drawnFor) return form;
  drawnFor = key;
  const pick = (name, label, kind) => {
    const input = el("input", { name, size: 20, placeholder: "Any", autocomplete: "off", value: q.get(name) ?? "" });
    input.addEventListener("change", () => submit());
    return el("label", {}, `${label} `, el("kigumi-picker", { source: "catalog/entity", kind }, input));
  };
  let where = null;
  if (d.environments.length) {
    const select = el("select", { name: "environment" }, el("option", { value: "" }, "Any"), ...d.environments.map((e) => el("option", { value: e.ref, selected: e.ref === q.get("environment") }, named(e))));
    select.addEventListener("change", () => submit());
    where = el("label", {}, "Environment ", select);
  }
  const search = byTeam ? null : el("input", { type: "search", name: "q", size: 20, placeholder: "Name or software", maxlength: 200, value: q.get("q") ?? "" });
  const clear = FILTERS.some((k) => q.get(k)) ? link(to(Object.fromEntries(FILTERS.map((k) => [k, ""]))), {}, "Clear") : null;
  form.replaceChildren(...[pick("owner", "Team", "group"), pick("within", "Part of", "system,domain"), where, search && el("label", {}, "Search ", search), el("button", { type: "submit", class: "secondary" }, "Filter"), clear].filter(Boolean));
  return form;
}

function submit() {
  return go(to(Object.fromEntries(FILTERS.map((k) => [k, form.elements.namedItem(k)?.value.trim() ?? ""]))));
}
form.addEventListener("submit", (e) => {
  e.preventDefault();
  submit();
});

// ---- the page ----

function draw(d) {
  actions.replaceChildren();
  const parts = [filters(d)];
  if (!d.entities) {
    parts.push(el("p", { class: "k-muted" }, FILTERS.concat(LIST).some((k) => query().get(k)) ? "Nothing matches these filters."
      : d.complete ? "Nothing here runs software yet. Add components, and a plugin that reads their deployments." : "Your services are still being looked at. This page updates by itself."));
  } else {
    const q = query();
    for (const k of [...q.keys()]) if (!KEEP.includes(k) || k === "limit") q.delete(k);
    const b = el("button", { type: "button", class: "secondary", title: "What is listed below, all pages" }, "Download CSV");
    b.addEventListener("click", () => location.assign(`${API}/export?${q}`));
    actions.append(b);
    if (!d.complete) parts.push(el("p", { class: "k-banner k-tone-info" }, "Some services are still being looked at, so some results can be missing."));
    parts.push(summary(d), trend(d), d.teams ? teams(d.teams) : list(d));
  }
  redraw(page, ...parts);
}

let shown = "";

async function load() {
  clearTimeout(timer);
  const mine = ++asked;
  page.setAttribute("aria-busy", "true");
  let next = POLL;
  try {
    const q = query();
    for (const k of [...q.keys()]) if (!KEEP.includes(k) && k !== "page") q.delete(k);
    q.set("limit", String(sizeOf(q)));
    const day = q.get("day");
    q.delete("day");
    let d;
    if (q.get("show") === "teams") {
      for (const k of ["show", "q", "limit", "page", ...LIST]) q.delete(k);
      const [overview, of] = await Promise.all([get(`/overview?${q}`), get(`/teams?${q}${day ? `&day=${encodeURIComponent(day)}` : ""}`)]);
      d = { ...overview, teams: of };
    } else d = await get(`/overview?${q}`);
    if (mine !== asked) return;
    if (!d.complete) next = WAIT;
    const now = location.search + JSON.stringify(d);
    if (now !== shown) draw(d); // what someone opened stays open
    shown = now;
  } catch (err) {
    if (mine !== asked) return;
    const retry = el("button", { type: "button", class: "secondary k-small" }, "Try again");
    retry.addEventListener("click", load);
    page.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load software support: ${err.message}`), retry);
    drawnFor = null;
    shown = "";
  }
  page.removeAttribute("aria-busy");
  // Not while someone is typing in a filter.
  timer = setTimeout(function again() {
    if (document.hidden || form.contains(document.activeElement)) timer = setTimeout(again, WAIT);
    else load();
  }, next);
}

addEventListener("popstate", load);
load();
