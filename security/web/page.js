// The Security page: what to fix first in everything the person can read.
// What is chosen is in the address, so any view is a link.

import { shareBar, standOut } from "/_kigumi/ui/bar.js";
import { lineChart } from "/_kigumi/ui/chart.js";
import { pager, SIZES } from "/_kigumi/ui/pager.js";
import { redraw } from "/_kigumi/ui/redraw.js";
import { format } from "/_kigumi/ui/time.js";
import { accept } from "./accept.js";
import { about, badge, count, dayText, DECISIONS, due, el, facts, fix, joined, KINDS, LEVELS, nameOf, number, percent, place, STATES, why } from "./levels.js";

await customElements.whenDefined("kigumi-shell");

const PREFIX = new URL(".", import.meta.url).pathname.replace(/\/assets\/$/, "");
const API = `/api${PREFIX}`;
const page = document.getElementById("page");
const actions = document.getElementById("actions");

const SIZE = 25;
const WAIT = 3000; // between looks while results are missing
const POLL = 60 * 1000;
const SHOW = { "": "Services", problems: "Problems", accepted: "Accepted", notScanned: "Not scanned", teams: "Teams" };
const AMONG = { affected: "Have it", accepted: "Need no fix", free: "Free of it", notScanned: "Not scanned" };
const FILTERS = ["owner", "within", "environment", "q"];
const OF_PROBLEMS = ["level", "kind", "fix", "tool"];
const LIST = ["state", "late", ...OF_PROBLEMS]; // narrow the list
const KEEP = [...FILTERS, ...LIST, "show", "limit", "day", "problem", "among"];

let timer = 0;
let asked = 0;

const query = () => new URLSearchParams(location.search);
const entityHref = (ref) => `/catalog/${ref.split(":")[0]}/${ref.slice(ref.indexOf(":") + 1)}`;
const named = (r) => r.title || nameOf(r.ref);

// to is the address with changes, from the list's first page.
function to(changes) {
  const q = query();
  for (const k of ["page", "accept", "entity"]) q.delete(k);
  for (const [k, v] of Object.entries(changes)) v ? q.set(k, v) : q.delete(k);
  return `?${q}`;
}

const none = (keys) => Object.fromEntries(keys.map((k) => [k, ""]));
const tab = (show, changes) => to({ ...none(LIST), problem: "", among: "", day: "", show, ...changes });
const problemHref = (id) => to({ problem: id, among: "" });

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

// ---- the summary ----

const LIST_NAMES = { kev: "known attacks", epss: "chance of an attack" };

function lists(d) {
  const old = Object.entries(d.lists).filter(([, l]) => l.source !== "off" && l.old);
  const off = Object.entries(d.lists).filter(([, l]) => l.source === "off");
  const out = [];
  if (old.length) {
    out.push(el("p", { class: "k-banner k-tone-warning" }, ...old.map(([k, l]) => `The list of ${LIST_NAMES[k]} ${l.checkedAt ? `is from ${format(l.checkedAt)}` : "couldn't be read yet"}. `), "Some problems can be more urgent than they are shown."));
  }
  if (off.length) out.push(el("p", { class: "k-meta" }, `Without the public ${off.length === 1 ? "list" : "lists"} of ${off.map(([k]) => LIST_NAMES[k]).join(" and ")}, levels go by severity.`));
  return out;
}

function summary(d) {
  const q = query();
  const parts = [];
  const items = [];
  for (const s of d.states) {
    if (!s.entities) continue;
    const [word, cls] = STATES[s.state];
    const on = q.get("state") === s.state;
    parts.push({ at: s.state, word, cls, count: s.entities, pick: () => go(tab("", { state: s.state })).then(toList) });
    items.push(el("li", {}, link(tab("", { state: on ? "" : s.state }), { class: cls, "data-at": s.state, "data-keep": `state-${s.state}`, "aria-current": on && "true", title: on ? "Show every level in the list" : "Show only these in the list" },
      el("strong", {}, number(s.entities)), word)));
  }
  const p = d.problems;
  const levels = LEVELS.slice(0, 3).filter((l) => p[l]);
  const open = levels.reduce((n, l) => n + p[l], 0);
  const sources = [d.lists.kev.source !== "off" && "CISA's list of known attacks", d.lists.epss.source !== "off" && "FIRST's EPSS scores"].filter(Boolean);
  return el("section", { class: "k-card", "aria-label": "Summary" },
    el("p", {}, open ? `${count(open, "problem", "problems")} to fix: ${levels.map((l) => `${number(p[l])} ${STATES[l][0].toLowerCase()}`).join(", ")}` : "No problems to fix",
      p.late ? " · " : "", p.late ? link(tab("", { late: "true" }), {}, `${number(p.late)} late`) : ""),
    el("p", { class: "k-meta" }, `${count(d.entities, "service", "services")}, by ${d.entities === 1 ? "its" : "their"} most urgent problem`),
    shareBar(parts, { large: true }), el("ul", { class: "k-counts" }, ...items),
    sources.length ? el("p", { class: "k-meta" }, `What to fix first goes by ${sources.join(" and ")}.`) : null, ...lists(d));
}

// ---- the lists ----

function table(heads, rows) {
  return el("div", { class: "k-scroll" }, el("table", {}, el("thead", {}, el("tr", {}, ...heads.map(([text, cls]) => el("th", { class: cls }, text)))), el("tbody", {}, ...rows)));
}

const who = (e, under) => el("td", {}, el("a", { href: entityHref(e.ref) }, named(e)), under ?? e.owner ? el("br") : "", under ?? (e.owner ? el("span", { class: "k-meta" }, named(e.owner)) : ""));
const zero = (n) => (n ? number(n) : "");

function services(items) {
  return table([["Service"], ["Level"], ["Now", "k-num"], ["Soon", "k-num"], ["Plan", "k-num k-wide-only"], ["Later", "k-num k-wide-only"], ["Due"]], items.map((e) => el("tr", {},
    who(e),
    el("td", {}, badge(e.state), !e.scanned && e.state !== "notScanned" ? el("br") : "", !e.scanned && e.state !== "notScanned" ? el("span", { class: "k-meta" }, "Not all scanned") : ""),
    el("td", { class: "k-num" }, zero(e.counts.fixNow)), el("td", { class: "k-num" }, zero(e.counts.fixSoon)),
    el("td", { class: "k-num k-wide-only" }, zero(e.counts.plan)), el("td", { class: "k-num k-wide-only" }, zero(e.counts.later)),
    el("td", {}, e.counts.late ? el("span", { class: "k-badge k-tone-danger" }, `${number(e.counts.late)} late`) : "", e.counts.late && e.nextDue ? el("br") : "",
      e.nextDue ? el("span", { class: e.counts.late ? "k-meta k-nowrap" : "k-nowrap" }, e.counts.late ? `Next ${dayText(e.nextDue)}` : dayText(e.nextDue)) : ""))));
}

const more = (shown, all) => (all > shown.length ? ` and ${number(all - shown.length)} more` : "");
const attacks = (p) => (p.exploited ? "Attacked" : p.likely >= 0.01 ? `${percent(p.likely)} chance of an attack` : "");

function problems(items) {
  return table([["Problem"], ["Level"], ["In"], ["Services", "k-num"], ["Teams", "k-wide-only"], ["Fix", "k-wide-only"]], items.map((p) => el("tr", {},
    el("td", { class: "k-roomy" }, link(problemHref(p.id), {}, p.id), p.title && p.title !== p.id ? el("br") : "", el("span", { class: "k-meta" }, joined(p.title !== p.id ? p.title : "", attacks(p)))),
    el("td", {}, badge(p.level), p.due ? el("br") : "", p.due ? el("span", { class: "k-meta k-nowrap" }, dayText(p.due)) : ""),
    el("td", {}, p.packages.length ? p.packages.join(", ") + more(p.packages, p.packageCount) : KINDS[p.kind]),
    el("td", { class: "k-num" }, number(p.entities)),
    el("td", { class: "k-wide-only" }, ...p.owners.flatMap((o, n) => [n ? ", " : "", link(to({ owner: o.ref }), { title: "Show only this team's" }, named(o))]), more(p.owners, p.teams)),
    el("td", { class: "k-wide-only" }, p.fixable ? "Yes" : "Not yet"))));
}

function accepted(items) {
  return table([["Problem"], ["Decision"], ["Until"], ["Reason", "k-wide-only"], ["Services", "k-num"]], items.map((a) => el("tr", {},
    el("td", { class: "k-roomy" }, link(problemHref(a.problem), {}, a.problem), el("br"), el("span", { class: "k-meta" }, "By ", named(a.owner))),
    el("td", {}, el("a", { href: entityHref(a.ref) }, DECISIONS[a.decision] ?? a.decision), a.notCounted ? el("br") : "", a.notCounted ? el("span", { class: "k-badge k-tone-warning" }, "Doesn't count") : "",
      a.notCounted ? el("br") : "", a.notCounted ? el("span", { class: "k-meta" }, a.notCounted) : ""),
    el("td", {}, a.until ? dayText(a.until) : "No end", a.daysLeft != null && a.daysLeft <= 14 ? el("br") : "", a.daysLeft != null && a.daysLeft <= 14 ? el("span", { class: "k-badge k-tone-warning" }, a.daysLeft <= 0 ? "Ends today" : `${count(a.daysLeft, "day", "days")} left`) : "",
      a.endsEarlier ? el("br") : "", a.endsEarlier ? el("span", { class: "k-meta" }, `Counts only until ${dayText(a.endsEarlier)}`) : ""),
    el("td", { class: "k-wide-only" }, a.reason, a.link ? " " : "", a.link ? el("a", { href: a.link, target: "_blank", rel: "noopener noreferrer" }, "Read more") : ""),
    el("td", { class: "k-num" }, number(a.entities)))));
}

function notScanned(items) {
  return table([["Service"], ["Team", "k-wide-only"], ["Why"]], items.map((e) => el("tr", {},
    who(e, ""), el("td", { class: "k-wide-only" }, e.owner ? link(to({ owner: e.owner.ref }), { title: "Show only this team's" }, named(e.owner)) : ""),
    el("td", {}, e.message ?? ""))));
}

const EMPTY = {
  "": "Nothing here has a known problem.",
  problems: "No problems to fix. Those that can wait are shown when you choose the level Later, or search.",
  accepted: "Nobody decided that a problem needs no fix.",
  notScanned: "Everything here is scanned.",
};

function tabs(now) {
  return el("nav", { class: "k-tabs", "aria-label": "List" }, ...Object.entries(SHOW).map(([k, word]) => link(tab(k), { "data-keep": `show-${k}`, "aria-current": k === now && "page" }, word)));
}

// choose is a filter of the list of problems alone.
function choose(name, label, options) {
  const now = query().get(name) ?? "";
  if (now && !options.some(([v]) => v === now)) options.push([now, now]);
  const select = el("select", { "data-keep": `pick-${name}` }, ...options.map(([v, w]) => el("option", { value: v, selected: v === now }, w)));
  select.addEventListener("change", () => go(to({ [name]: select.value })));
  return el("label", {}, `${label} `, select);
}

function pages(total, shown, label) {
  const q = query();
  const size = sizeOf(q);
  const at = Math.max(1, Number(q.get("page")) || 1);
  return total > SIZES[0] ? pager({
    page: at, pages: Math.ceil(total / size), start: (at - 1) * size, count: shown, total, size, label,
    on: {
      page: (p) => go(pageHref(p)).then(() => document.getElementById("list")?.scrollIntoView({ block: "start" })),
      size: (n) => go(to({ limit: n === SIZE ? "" : String(n) })),
    },
  }) : null;
}

function list(d) {
  const { items, total, tools } = d.list;
  const q = query();
  const show = SHOW[q.get("show")] ? q.get("show") : "";
  const narrowed = [];
  if (show !== "problems" && q.get("state")) narrowed.push(STATES[q.get("state")]?.[0] ?? q.get("state"));
  if (q.get("late")) narrowed.push("Late");
  const head = narrowed.length ? el("div", { class: "k-toolbar" }, ...narrowed.map((t) => el("span", { class: "k-badge" }, t)), link(to(none(LIST)), { class: "k-meta" }, "Show all")) : null;
  const picks = show === "problems" ? el("div", { class: "k-toolbar k-fields k-small" },
    choose("level", "Level", [["", "To fix"], ...LEVELS.map((l) => [l, STATES[l][0]])]),
    choose("kind", "Kind", [["", "Any"], ...Object.entries(KINDS)]),
    choose("fix", "Fix", [["", "Any"], ["yes", "Has a fix"], ["no", "No fix yet"]]),
    choose("tool", "Found by", [["", "Any"], ...tools.map((t) => [t, t])])) : null;
  const filtered = narrowed.length || OF_PROBLEMS.concat(FILTERS).some((k) => q.get(k));
  return el("section", { id: "list" }, tabs(show), head, picks,
    items.length ? ({ problems, accepted, notScanned }[show] ?? services)(items) : el("p", { class: "k-muted" }, filtered ? "Nothing matches these filters." : EMPTY[show]),
    pages(total, items.length, "Pages of the list"));
}

const sizeOf = (q) => (SIZES.includes(Number(q.get("limit"))) ? Number(q.get("limit")) : SIZE);

function pageHref(p) {
  const q = query();
  p > 1 ? q.set("page", String(p)) : q.delete("page");
  return `?${q}`;
}

// ---- over time ----

const TREND = [["fixNow", "Fix now", "k-tone-danger"], ["fixSoon", "Fix soon", "k-tone-warning"], ["plan", "Plan", "k-tone-info"], ["later", "Later", "k-color-teal"], ["late", "Late", "k-color-purple"]];

// overTime is the chart of the last 90 days. A level that is chosen has it, and
// its scale, to itself: beside many that can wait a few urgent ones are a flat
// line.
function overTime(days) {
  const q = query();
  const pick = q.get("late") ? "late" : q.get("show") === "problems" ? q.get("level") : q.get("state");
  const chosen = TREND.filter(([k]) => k === pick);
  const shown = chosen.length ? chosen : TREND.filter(([k]) => k !== "later" && days.some((d) => d[k]));
  return el("section", { class: "k-card" }, el("h2", { class: "k-subhead" }, "Over time"),
    days.length < 2 ? el("p", { class: "k-muted" }, "The first day is being counted. The chart starts tomorrow.")
      : shown.length ? lineChart({ label: "Open problems by level", points: days, series: shown.map(([key, name, cls]) => ({ key, at: key, name, cls })) })
        : el("p", { class: "k-muted" }, "No problems to fix on any of these days."));
}

// teams is how each team stood when a day ended.
function teams(h) {
  const input = el("input", { type: "date", value: h.day, min: h.firstDay || h.day, max: new Date().toISOString().slice(0, 10), "data-keep": "day" });
  input.addEventListener("change", () => input.value && input.checkValidity() && go(to({ day: input.value })));
  const total = h.teams.reduce((n, t) => { for (const k of ["entities", "scanned", "fixNow", "fixSoon", "plan", "later", "late", "accepted"]) n[k] = (n[k] ?? 0) + t[k]; return n; }, {});
  const cells = (t) => [number(t.entities), t.entities ? percent(t.scanned / t.entities) : "", zero(t.fixNow), zero(t.fixSoon), zero(t.plan), zero(t.later), zero(t.late), zero(t.accepted)];
  const wide = ["", "", "", "", " k-wide-only", " k-wide-only", "", " k-wide-only"];
  return el("section", { id: "list" }, tabs("teams"),
    el("div", { class: "k-toolbar k-small" }, el("label", { class: "k-beside" }, "On ", input)),
    h.teams.length ? table([["Team"], ["Services", "k-num"], ["Scanned", "k-num"], ["Now", "k-num"], ["Soon", "k-num"], ["Plan", "k-num k-wide-only"], ["Later", "k-num k-wide-only"], ["Late", "k-num"], ["Accepted", "k-num k-wide-only"]],
      [...h.teams.map((t) => el("tr", {}, el("td", {}, t.owner ? link(to({ owner: t.owner.ref }), { title: "Show only this team's" }, named(t.owner)) : "No owner"), ...cells(t).map((v, i) => el("td", { class: `k-num${wide[i]}` }, v)))),
        h.teams.length > 1 ? el("tr", {}, el("th", { scope: "row" }, "All"), ...cells(total).map((v, i) => el("td", { class: `k-num${wide[i]}` }, el("strong", {}, v)))) : ""])
      : el("p", { class: "k-muted" }, "Nothing was counted by that day."),
    el("p", { class: "k-meta" }, "Each day is as it ended in UTC, for the services that are still there."));
}

// ---- one problem ----

function one(d) {
  const p = d.problem;
  const among = AMONG[query().get("among")] ? query().get("among") : "affected";
  const back = link(to({ problem: "", among: "", show: query().get("show") || "problems" }), {}, "All problems");
  const head = p ? el("section", { class: "k-card" }, el("div", { class: "k-title" }, el("h2", {}, d.id), badge(p.level)),
    ...about(p),
    el("p", {}, el("strong", {}, "What to do: "), fix(p)), facts(p))
    : el("section", { class: "k-card" }, el("h2", {}, d.id),
      el("p", {}, d.counts.notScanned ? `No scan found it. ${count(d.counts.notScanned, "service isn't", "services aren't")} scanned, so ${d.counts.notScanned === 1 ? "it" : "they"} can have it.` : "No scan found it, and everything here is scanned."),
      d.exploited ? el("p", { class: "k-banner k-tone-warning" }, `Attackers use it, known since ${dayText(d.exploited.since)}.`) : null);
  const parts = el("nav", { class: "k-tabs", "aria-label": "Services" }, ...Object.entries(AMONG).map(([k, word]) =>
    link(to({ among: k === "affected" ? "" : k }), { "data-keep": `among-${k}`, "aria-current": k === among && "page" }, `${word} (${number(d.counts[k])})`)));
  const items = d.list.items;
  const rows = among === "notScanned" ? notScanned(items)
    : among === "free" ? table([["Service"], ["Last scan"]], items.map((e) => el("tr", {}, who(e), el("td", {}, e.oldestScanAt ? format(e.oldestScanAt) : ""))))
      : table([["Service"], ["Level"], ["In"], ["Why", "k-wide-only"], [among === "accepted" ? "Decided by" : ""]], items.map((e) => {
        const first = e.items[0];
        return el("tr", {}, who(e), el("td", {}, badge(first.level), first.due && among === "affected" ? el("br") : "", among === "affected" ? el("span", { class: "k-meta k-nowrap" }, due(first)) : ""),
          el("td", {}, el("ul", { class: "k-lines" }, ...e.items.map((i) => el("li", {}, place(i), i.package?.fixedIn.length ? el("br") : "", i.package?.fixedIn.length ? el("span", { class: "k-meta" }, `Fixed in ${i.package.fixedIn.join(", ")}`) : "")))),
          el("td", { class: "k-wide-only" }, why(first)),
          el("td", {}, among === "accepted" ? (first.decided?.ref ? el("a", { href: entityHref(first.decided.ref) }, nameOf(first.decided.ref)) : `In ${first.tools.map((t) => t.name).join(", ")}`)
            : link(to({ accept: first.key, entity: e.ref }), {}, "Accept\u00a0risk")));
      }));
  return [el("p", {}, back), head, el("section", { id: "list" }, parts,
    items.length ? rows : el("p", { class: "k-muted" }, { affected: "No service you can see has it.", accepted: "Nobody decided that it needs no fix.", free: "No service was checked and is free of it.", notScanned: "Everything here is scanned." }[among]),
    pages(d.list.total, items.length, "Pages of services"))];
}

// offer opens the dialog the address asks for, once.
let offered = "";
async function offer() {
  const q = query();
  const [key, entity] = [q.get("accept"), q.get("entity")];
  const now = key && entity ? `${key} ${entity}` : "";
  if (!now || now === offered) return;
  offered = now;
  try {
    const got = await get(`/entity/problems?${new URLSearchParams({ ref: entity, q: q.get("problem") ?? "", limit: 200 })}`);
    const p = got.items.find((i) => i.key === key);
    if (!p) throw new Error("it isn't open there any more");
    await accept(p, { entity, owner: got.owner, acceptance: got.acceptance });
  } catch (err) {
    page.prepend(el("p", { class: "k-error", role: "alert" }, `Couldn't prepare the file: ${err.message}`));
  }
  offered = "";
  history.replaceState(null, "", to({}));
}

// ---- filters ----

standOut(page);

const form = el("form", { class: "k-toolbar k-fields k-small", role: "search" });
let drawnFor = null;

// filters draws the form when what it holds isn't what the address says, so
// that typing in it isn't disturbed.
function filters(d) {
  const q = query();
  const show = q.get("show") ?? "";
  const key = JSON.stringify([d.environments, show, ...FILTERS.map((k) => q.get(k))]);
  if (key === drawnFor) return form;
  drawnFor = key;
  const pick = (name, label, kind) => {
    const input = el("input", { name, size: 20, placeholder: "Any", autocomplete: "off", value: q.get(name) ?? "" });
    input.addEventListener("change", () => submit());
    return el("label", {}, `${label} `, el("kigumi-picker", { source: "catalog/entity", kind }, input));
  };
  let where = null;
  if (d.environments?.length) {
    const select = el("select", { name: "environment" }, el("option", { value: "" }, "Any"), ...d.environments.map((e) => el("option", { value: e.ref, selected: e.ref === q.get("environment") }, named(e))));
    select.addEventListener("change", () => submit());
    where = el("label", {}, "Environment ", select);
  }
  const search = show === "teams" ? null : el("input", { type: "search", name: "q", size: 24, placeholder: show === "problems" ? "CVE, package or file" : show === "accepted" ? "Problem or reason" : "Service or CVE", maxlength: 200, value: q.get("q") ?? "" });
  const clear = FILTERS.some((k) => q.get(k)) ? link(to(none(FILTERS)), {}, "Clear") : null;
  form.replaceChildren(...[pick("owner", "Team", "group"), pick("within", "Part of", "system,domain"), where, search && el("label", {}, "Search ", search), el("button", { type: "submit", class: "secondary" }, "Filter"), clear].filter(Boolean));
  return form;
}

function submit() {
  const v = Object.fromEntries(FILTERS.map((k) => [k, form.elements.namedItem(k)?.value.trim() ?? ""]));
  // The name of a problem goes to what has it, wherever that is typed.
  if (/^(cve|ghsa)-[\w-]+$/i.test(v.q)) return go(to({ ...v, q: "", problem: v.q }));
  return go(to(v));
}
form.addEventListener("submit", (e) => {
  e.preventDefault();
  submit();
});

// ---- the page ----

function csv(show) {
  const q = query();
  for (const k of [...q.keys()]) if (!KEEP.includes(k) || ["limit", "problem", "among"].includes(k)) q.delete(k);
  show ? q.set("show", show) : q.delete("show");
  const b = el("button", { type: "button", class: "secondary", title: "What is listed below, all pages" }, "Download CSV");
  b.addEventListener("click", () => location.assign(`${API}/export?${q}`));
  return b;
}

function draw(d) {
  const q = query();
  actions.replaceChildren();
  if (q.get("problem")) return redraw(page, ...one(d));
  const parts = [filters(d)];
  if (!d.entities) {
    parts.push(el("p", { class: "k-muted" }, FILTERS.some((k) => q.get(k)) ? "Nothing matches these filters."
      : d.complete ? "Nothing here runs software yet. Add components, and a plugin that reads their deployments." : "Your services are still being looked at. This page updates by itself."));
  } else {
    actions.append(csv(q.get("show")));
    if (!d.complete) parts.push(el("p", { class: "k-banner k-tone-info" }, "Some services are still being looked at, so some results can be missing."));
    parts.push(summary(d), overTime(d.trend), d.teams ? teams(d.teams) : list(d));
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
    let d;
    if (q.get("problem")) {
      q.set("id", q.get("problem"));
      for (const k of ["problem", "show", "day", "q", ...LIST]) q.delete(k);
      d = await get(`/problem?${q}`);
    } else {
      const day = q.get("day");
      for (const k of ["day", "among"]) q.delete(k);
      if (q.get("show") === "teams") {
        for (const k of ["show", "q", "limit", "page", ...LIST]) q.delete(k);
        const [overview, of] = await Promise.all([get(`/overview?${q}`), get(`/teams?${q}${day ? `&day=${encodeURIComponent(day)}` : ""}`)]);
        d = { ...overview, teams: of };
      } else d = await get(`/overview?${q}`);
    }
    if (mine !== asked) return;
    if (!d.complete) next = WAIT;
    const now = location.search + JSON.stringify(d);
    if (now !== shown) draw(d); // what someone opened stays open
    shown = now;
    offer();
  } catch (err) {
    if (mine !== asked) return;
    const retry = el("button", { type: "button", class: "secondary k-small" }, "Try again");
    retry.addEventListener("click", load);
    page.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load security problems: ${err.message}`), retry);
    drawnFor = null;
    shown = "";
  }
  page.removeAttribute("aria-busy");
  // Not while someone is typing in a filter, or reads a dialog.
  timer = setTimeout(function again() {
    if (document.hidden || form.contains(document.activeElement) || document.querySelector("dialog[open]")) timer = setTimeout(again, WAIT);
    else load();
  }, next);
}

addEventListener("popstate", load);
load();
