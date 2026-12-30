// The Scorecards page: how everything the person can read does on one
// scorecard. What is chosen is in the address, so any view is a link.

import { format, formatDate } from "/_kigumi/ui/time.js";
import { pager, SIZES } from "/_kigumi/ui/pager.js";

await customElements.whenDefined("kigumi-shell");

const PREFIX = new URL(".", import.meta.url).pathname.replace(/\/assets\/$/, "");
const API = `/api${PREFIX}`;
const page = document.getElementById("page");
const actions = document.getElementById("actions");

const SIZE = 25;
const FIXES = 5; // checks shown as the most common
const GROUPS = 10; // rows before Show all
const WAIT = 3000; // between looks while it is checked again
const REFRESH = 5 * 60 * 1000; // while events arrive; else every POLL
const POLL = 60 * 1000;
const CHANGED = "scorecard.result.changed.v1";
const SOON = 5000; // after an event: others follow it
const BY = { system: ["System", "No system"], domain: ["Domain", "No domain"], owner: ["Team", "No owner"] };
const LIST = ["level", "state", "check"]; // narrow the list, not the counts
const KEEP = ["scorecard", "owner", "within", "q", "by", "limit", ...LIST];

const shell = document.querySelector("kigumi-shell");
let timer = 0;
let asked = 0;
let allGroups = false;
let soon = false; // an event has it loaded again
let heard = 0; // when the last one came

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  e.append(...children.filter((c) => c != null && c !== ""));
  return e;
}

const number = (n) => new Intl.NumberFormat().format(n);
const things = (n) => `${number(n)} ${n === 1 ? "entity" : "entities"}`;
const query = () => new URLSearchParams(location.search);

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

const nameOf = (ref) => {
  const [ns, name] = ref.slice(ref.indexOf(":") + 1).split("/");
  return ns === "default" ? name : `${ns}/${name}`;
};
const entityHref = (ref) => `/catalog/${ref.split(":")[0]}/${ref.slice(ref.indexOf(":") + 1)}`;

// standing is a place on the scorecard as people read it, and its colour.
function standing(card, s) {
  if (s.state === "notEnoughData") return ["Not enough data", "k-tone-warning"];
  const l = card.levels.find((x) => x.id === s.level);
  return l ? [l.title, `k-color-${l.color}`] : [card.unrated, "k-color-gray"];
}

// levelIs narrows the list to a place on the scorecard, or no longer.
const levelIs = (s, on = true) => ({ level: on ? s.level : "", state: on && !s.level ? s.state : "" });

// showing goes to a view of the list, and to the list when it's out of sight.
async function showing(changes) {
  await go(to(changes));
  const h = document.getElementById("entities");
  if (h && h.getBoundingClientRect().top > innerHeight * 0.8) h.scrollIntoView({ behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
}

// bar has a part for each level. narrow is what else a click on one asks
// for; without it they can't be clicked. The levels above and the names
// beside the bars do the same for who uses a keyboard.
function bar(card, standings, counts, { large = false, narrow = null } = {}) {
  const said = [];
  const all = counts.reduce((a, n) => a + n, 0);
  const b = el("div", { class: large ? "k-bar k-bar-large" : "k-bar", role: "img" });
  standings.forEach((s, i) => {
    if (!counts[i]) return;
    const [word, cls] = standing(card, s);
    said.push(`${word}: ${number(counts[i])}`);
    const part = el("span", { class: `k-tip ${cls}`, "data-at": i, "data-tip": `${word}: ${number(counts[i])} of ${number(all)} (${Math.round((counts[i] / all) * 100)}%)` });
    part.style.flex = `${counts[i]} 0 0`;
    if (narrow) {
      part.classList.add("sc-pick");
      part.addEventListener("click", () => showing({ ...levelIs(s), ...narrow }));
    }
    b.append(part);
  });
  b.setAttribute("aria-label", said.join(", "));
  return b;
}

function levels(d) {
  const { scorecard: card, standings } = d;
  const q = query();
  const items = standings.map((s, i) => {
    if (!s.entities && s.state !== "rated") return null;
    const [word, cls] = standing(card, s);
    const on = s.level ? q.get("level") === s.level : q.get("state") === s.state;
    return el("li", {}, link(to(levelIs(s, !on)), { class: cls, "data-at": i, "aria-current": on && "true", title: on ? "Show every level in the list" : "Show only these in the list" },
      el("strong", {}, number(s.entities)), word, el("span", { class: "k-meta" }, `${Math.round((s.entities / d.entities) * 100)}%`)));
  });
  return el("section", { class: "k-card", "aria-label": card.title },
    el("h2", { class: "k-subhead" }, card.title),
    card.description ? el("p", { class: "k-muted" }, card.description) : null,
    el("p", { class: "k-meta" }, things(d.entities), d.checkedAt ? ` · Last checked ${format(d.checkedAt)}` : "", d.checking ? " · Checking again…" : ""),
    bar(card, standings, standings.map((s) => s.entities), { large: true, narrow: {} }),
    el("ul", { class: "sc-levels" }, ...items.filter(Boolean)));
}

// Pointing at a level stands it out: from the list of levels, in every bar;
// from a part of a bar, in that bar and in the list.
function standOut(e) {
  const at = e.target.closest?.("[data-at]");
  for (const old of page.querySelectorAll(".sc-out, .sc-on")) old.classList.remove("sc-out", "sc-on");
  if (!at) return;
  const own = at.closest(".k-bar");
  for (const group of own ? [own, page.querySelector(".sc-levels")] : page.querySelectorAll(".k-bar, .sc-levels")) {
    const same = group?.querySelector(`[data-at="${at.dataset.at}"]`);
    group?.classList.add("sc-out");
    same?.classList.add("sc-on");
  }
}
for (const type of ["pointerover", "pointerleave", "focusin", "focusout"]) page.addEventListener(type, standOut);

const GOAL = { reached: ["Reached", "k-tone-ok"], missed: ["Missed", "k-tone-danger"], open: null };

function goals(d) {
  if (!d.goals.length) return null;
  return el("section", { class: "k-card" }, el("h2", { class: "k-subhead" }, "Goals"),
    el("ul", { class: "k-list" }, ...d.goals.map((g) => {
      const level = d.scorecard.levels.find((l) => l.id === g.level);
      const b = GOAL[g.state];
      const share = g.percent < 100 ? `, ${number(g.needed)} needed` : "";
      // A date alone is that day everywhere, so it is read at noon.
      const due = `Due ${formatDate(new Date(`${g.by}T12:00:00`))}`;
      return el("li", {}, el("div", { class: "k-title" }, el("strong", {}, g.title), b ? el("span", { class: `k-badge ${b[1]}` }, b[0]) : null),
        el("span", { class: "k-meta" }, g.entities ? `${number(g.reached)} of ${number(g.entities)} at ${level.title}${level === d.scorecard.levels.at(-1) ? "" : " or above"}${share} · ${due}` : `Nothing to count here yet · ${due}`),
        g.entities ? el("progress", { class: `k-progress k-color-${level.color}`, value: Math.min(g.reached, g.needed), max: g.needed, "aria-label": g.title }) : null);
    })));
}

function fixes(d) {
  const open = d.checks.filter((c) => c.failing + c.unknown > 0);
  const q = query();
  return el("section", { class: "k-card" }, el("h2", { class: "k-subhead" }, "Most common to fix"),
    open.length ? el("ul", { class: "k-list" }, ...open.slice(0, FIXES).map((c) => {
      const k = d.scorecard.checks.find((x) => x.id === c.id);
      const on = q.get("check") === c.id;
      const said = [c.failing ? `${number(c.failing)} fail` : "", c.unknown ? `${number(c.unknown)} unknown` : ""].filter(Boolean).join(", ");
      return el("li", {}, el("div", { class: "k-title" }, link(to({ check: on ? "" : c.id }), { "aria-current": on && "true" }, k.title), el("span", { class: "k-meta k-num" }, said)),
        el("span", { class: "k-meta" }, k.message));
    })) : el("p", { class: "k-muted" }, "Every check passes."));
}

function groups(d) {
  const { by, items, total } = d.groups;
  const [, none] = BY[by];
  const tabs = el("nav", { class: "k-tabs", "aria-label": "Group by" },
    ...Object.entries(BY).map(([k, [word]]) => link(to({ by: k === "system" ? "" : k }), { "aria-current": k === by && "page" }, `By ${word.toLowerCase()}`)));
  const rows = (allGroups ? items : items.slice(0, GROUPS)).map((g) => {
    const name = g.ref ? link(to(by === "owner" ? { owner: g.ref } : { within: g.ref }), { title: "Show only these" }, g.title ?? nameOf(g.ref)) : el("span", { class: "k-muted" }, none);
    return el("tr", {}, el("td", {}, name), el("td", { class: "sc-wide" }, bar(d.scorecard, d.standings, g.counts, { narrow: g.ref ? { [by === "owner" ? "owner" : "within"]: g.ref } : null })), el("td", { class: "k-num" }, number(g.entities)));
  });
  const more = items.length > GROUPS && !allGroups ? el("button", { type: "button", class: "secondary k-small" }, `Show all ${number(items.length)}`) : null;
  more?.addEventListener("click", () => {
    allGroups = true;
    draw(d);
  });
  return el("section", {}, tabs, el("table", { class: "k-middle" },
    el("thead", {}, el("tr", {}, el("th", {}, BY[by][0]), el("th", {}, "Levels"), el("th", { class: "k-num" }, "Entities"))),
    el("tbody", {}, ...rows)), more,
  allGroups && total > items.length ? el("p", { class: "k-meta" }, `Showing ${number(items.length)} of ${number(total)}. Filter to see others.`) : null);
}

function list(d) {
  const { scorecard: card } = d;
  const { items, total } = d.list;
  const q = query();
  const narrowed = [];
  if (q.get("level") || q.get("state")) narrowed.push(standing(card, { level: q.get("level"), state: q.get("state") })[0]);
  if (q.get("check")) narrowed.push(`To fix: ${card.checks.find((c) => c.id === q.get("check"))?.title ?? q.get("check")}`);
  const head = el("div", { class: "k-title" }, el("h2", { class: "k-subhead", id: "entities" }, "Entities"),
    ...narrowed.map((t) => el("span", { class: "k-badge" }, t)),
    narrowed.length ? link(to(Object.fromEntries(LIST.map((k) => [k, ""]))), { class: "k-meta" }, "Show all") : null);
  if (!items.length) return el("section", { id: "list" }, head, el("p", { class: "k-muted" }, "Nothing matches these filters."));
  const scored = card.method === "score";
  const rows = items.map((e) => {
    const [word, cls] = standing(card, e);
    const first = card.checks.find((c) => c.id === e.next?.checks[0]);
    const more = (e.next?.checks.length ?? 0) - 1;
    return el("tr", {},
      el("td", {}, el("a", { href: entityHref(e.ref) }, e.title ?? nameOf(e.ref)), e.owner ? el("br") : "", e.owner ? el("span", { class: "k-meta" }, e.ownerTitle ?? nameOf(e.owner)) : ""),
      el("td", {}, el("span", { class: `k-badge ${cls}` }, word)),
      scored ? el("td", { class: "k-num" }, e.score == null ? "" : String(e.score)) : null,
      el("td", { class: "k-num" }, `${e.passing} of ${e.counted}`),
      el("td", { class: "sc-hide" }, first ? first.title : "", more > 0 ? el("span", { class: "k-meta" }, ` and ${more} more`) : ""),
      el("td", { class: "sc-hide" }, formatDate(e.since)));
  });
  const size = sizeOf(q);
  const at = Math.max(1, Number(q.get("page")) || 1);
  return el("section", { id: "list" }, head,
    el("div", { class: "sc-scroll" }, el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Name"), el("th", {}, "Level"), scored ? el("th", { class: "k-num" }, "Score") : null, el("th", { class: "k-num" }, "Checks passed"),
        el("th", { class: "sc-hide" }, "Fix next"), el("th", { class: "sc-hide" }, "Since"))),
      el("tbody", {}, ...rows))),
    total > SIZES[0] ? pager({
      page: at, pages: Math.ceil(total / size), start: (at - 1) * size, count: items.length, total, size, label: "Pages of entities",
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

const form = el("form", { class: "k-toolbar k-small", role: "search" });
let drawnFor = null;

// filters draws the form when what it holds isn't what the address says, so
// that typing in it isn't disturbed.
function filters(d) {
  const q = query();
  const key = JSON.stringify([d.scorecard.ref, d.scorecards, q.get("owner"), q.get("within"), q.get("q")]);
  if (key === drawnFor) return form;
  drawnFor = key;
  const pick = (name, label, kind) => {
    const input = el("input", { name, size: 20, placeholder: "Any", autocomplete: "off", value: q.get(name) ?? "" });
    input.addEventListener("change", () => submit());
    return el("label", {}, `${label} `, el("kigumi-picker", { source: "catalog/entity", kind }, input));
  };
  let choose = null;
  if (d.scorecards.length > 1) {
    const select = el("select", { name: "scorecard" }, ...d.scorecards.map((c) => el("option", { value: c.ref, selected: c.ref === d.scorecard.ref }, c.title)));
    // Another scorecard has other levels and checks.
    select.addEventListener("change", () => go(to({ scorecard: select.value, level: "", state: "", check: "" })));
    choose = el("label", {}, "Scorecard ", select);
  }
  const search = el("input", { type: "search", name: "q", size: 20, placeholder: "Any", maxlength: 200, value: q.get("q") ?? "" });
  const clear = ["owner", "within", "q"].some((k) => q.get(k)) ? link(to({ owner: "", within: "", q: "" }), {}, "Clear") : null;
  form.replaceChildren(...[choose, pick("owner", "Team", "group"), pick("within", "Part of", "system,domain"), el("label", {}, "Name ", search), el("button", { type: "submit", class: "secondary" }, "Filter"), clear].filter(Boolean));
  return form;
}

function submit() {
  const of = (name) => form.elements.namedItem(name)?.value.trim() ?? "";
  return go(to({ owner: of("owner"), within: of("within"), q: of("q") }));
}
form.addEventListener("submit", (e) => {
  e.preventDefault();
  submit();
});

// ---- the page ----

function buttons(d) {
  const out = [];
  if (d.canCheck) {
    const b = el("button", { type: "button", class: "secondary", title: "Check every entity right away. It's done every hour by itself." }, d.checking ? "Checking…" : "Check again");
    b.disabled = d.checking;
    b.addEventListener("click", () => again(d.scorecard.ref, b));
    out.push(b);
  }
  if (d.entities) {
    const q = query();
    q.set("scorecard", d.scorecard.ref);
    for (const k of [...q.keys()]) if (!KEEP.includes(k) || k === "by" || k === "limit") q.delete(k);
    const b = el("button", { type: "button", class: "secondary", title: "The entities listed below, all pages" }, "Download CSV");
    b.addEventListener("click", () => location.assign(`${API}/export?${q}`));
    out.push(b);
  }
  actions.replaceChildren(...out);
}

async function again(ref, b) {
  b.disabled = true;
  b.textContent = "Checking…";
  try {
    const r = await fetch(`${API}/check?scorecard=${encodeURIComponent(ref)}`, { method: "POST", headers: { Accept: "application/json" } });
    if (!r.ok) throw new Error((await r.json().catch(() => ({})))?.error?.message ?? `HTTP ${r.status}`);
    await load();
  } catch (err) {
    b.disabled = false;
    b.textContent = "Check again";
    problem(err.message);
  }
}

function problem(text) {
  page.querySelector(".k-error")?.remove();
  page.prepend(el("p", { class: "k-error", role: "alert" }, text));
}

function draw(d) {
  if (!d.scorecard) {
    actions.replaceChildren();
    page.replaceChildren(el("p", { class: "k-muted" }, d.complete ? "No scorecards yet. Add a Scorecard to the catalog to measure your services against a standard." : "Scorecards are still loading. Try again in a minute."));
    return;
  }
  buttons(d);
  const parts = [filters(d)];
  if (!d.entities) {
    const filtered = ["owner", "within", "q"].some((k) => query().get(k));
    parts.push(el("p", { class: "k-muted" }, filtered ? "Nothing matches these filters." : d.complete ? "Nothing in the catalog is measured by this scorecard yet." : "Results are being worked out. This page updates by itself."));
  } else {
    if (!d.complete) parts.push(el("p", { class: "k-banner k-tone-info" }, "Results are still being worked out, so some can be missing."));
    parts.push(levels(d), el("div", { class: "k-grid sc-two" }, ...[goals(d), fixes(d)].filter(Boolean)), groups(d), list(d));
  }
  page.replaceChildren(...parts);
}

async function load() {
  clearTimeout(timer);
  soon = false;
  const mine = ++asked;
  page.setAttribute("aria-busy", "true");
  let next = shell?.events?.live ? REFRESH : POLL;
  const from = Date.now();
  try {
    const q = query();
    for (const k of [...q.keys()]) if (!KEEP.includes(k) && k !== "page") q.delete(k);
    q.set("limit", String(sizeOf(q)));
    const r = await fetch(`${API}/overview?${q}`, { headers: { Accept: "application/json" } });
    const d = await r.json().catch(() => ({}));
    if (mine !== asked) return;
    if (!r.ok) throw new Error(d?.error?.message ?? `HTTP ${r.status}`);
    // Results are kept for a moment, so these can be older than the event.
    if (from - d.age * 1000 < heard) next = SOON;
    if (d.checking || !d.complete) next = WAIT;
    draw(d);
  } catch (err) {
    if (mine !== asked) return;
    const retry = el("button", { type: "button", class: "secondary k-small" }, "Try again");
    retry.addEventListener("click", load);
    page.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load scorecards: ${err.message}`), retry);
    drawnFor = null;
  }
  page.removeAttribute("aria-busy");
  wait(soon ? SOON : next); // an event came meanwhile
}

// wait loads again after ms, but not while someone is typing in a filter.
function wait(ms) {
  clearTimeout(timer);
  timer = setTimeout(function again() {
    if (document.hidden || form.contains(document.activeElement)) timer = setTimeout(again, WAIT);
    else load();
  }, ms);
}

// A stream of changes loads it every SOON, not after the last one.
shell?.events?.on?.("*", (e) => {
  if (!e.relist && e.type !== CHANGED) return;
  if (!e.relist) heard = Date.now();
  if (soon) return;
  soon = true;
  wait(SOON);
});

addEventListener("popstate", load);
load();
