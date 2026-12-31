// <kigumi-picker>: suggests values as one types in the <input> it wraps, from
// a picker.v1 picker. shell.js loads this module; pages see no difference.
//
//   <kigumi-picker name="user"><input name="owner"></kigumi-picker>
//   <kigumi-picker source="catalog/entity" kind="Component" multiple max="5"><input name="services"></kigumi-picker>
//
// name asks for a named picker, which kigumi.yml maps to a source and its
// parameters (GET /_kigumi/pickers), so the operator decides what answers;
// the element takes no parameters of its own then. source="<plugin>/<id>"
// names a picker.v1 picker directly, and the element's other attributes are
// its parameters, such as kind or owner (comma-separated for several). Not
// both. A picker only suggests: whoever takes the value checks it again.
//
// One value: the input stays a plain input holding the value, which one can
// also type, and without the picker (unknown name, 403, 404) or before this
// script runs it is just a text field. Several (multiple): the input becomes
// the hidden holder of the values, comma-separated, and a text box with
// the chosen ones as chips takes its place. Values never hold commas.
//
// depends names the form controls whose values narrow what the picker offers,
// such as a field that takes the services of the team chosen in another:
// "TEAM" or "TEAM ENV", the controls' names. Each request carries their
// values as repeated `values=NAME=value` parameters (an empty one as
// `values=NAME=`), read when it is made from the closest <form>, or the
// document without one, so the picker offers what fits what the form holds
// now. When one changes, the chosen values that are no longer offered are
// removed, and the user is told.
//
// Several sources in one field: <kigumi-picker-source> children, each a
// source (or a name) with its own parameters and an optional label, and no
// source or name on the picker itself:
//
//   <kigumi-picker multiple>
//     <kigumi-picker-source source="catalog/entity" kind="component" label="Components"></kigumi-picker-source>
//     <kigumi-picker-source name="github-repos"></kigumi-picker-source>
//     <input name="targets">
//   </kigumi-picker>
//
// Every source is asked at once with the same text, each with its own
// parameters, cursor and a time limit; the answers are drawn in the order the
// sources are written, each source's rows in its own order, under the group
// the provider gives or else the source's label. One that fails, times out,
// or is not there or not allowed shows a line "<label> is unavailable" in its
// place; the others still show. The children are read when the element is
// connected; changing them later changes nothing. One source, or none as a
// child, is the picker as before.
//
// Everything the user reads is in STRINGS, so one table translates it.

const STRINGS = {
  chosen: "Chosen",
  remove: "Remove {label}",
  missing: "missing",
  missingWhy: "This value doesn't exist, or you don't have access to it.",
  notAllowed: "not allowed",
  starred: "Starred",
  recent: "Recent",
  other: "Suggestions",
  loadMore: "Load more",
  loading: "Loading",
  suggestions: { one: "{n} suggestion", other: "{n} suggestions" },
  none: "No suggestions",
  added: "Added {label}",
  removed: "Removed {label}",
  removedWhy: "Removed {label}: no longer offered",
  chooseFirst: "Choose {fields} first",
  and: " and ",
  atMost: "At most {n}",
  full: "You can add at most {n}",
  chooseOne: "Choose at least one.",
  chooseAtLeast: "Choose at least {n}.",
  chooseAtMost: "Choose at most {n}.",
  problems: { one: "{n} problem", other: "{n} problems" },
  open: "Open",
  cannotPick: "Can't be picked: {why}",
  limited: "Limited",
  limitedWhy: "You can find this but not open it, so only a little is shown.",
  placeholderMore: "Find another",
  unavailable: "{label} is unavailable",
  createNew: "Create new\u2026",
};

// The element's own attributes, never a picker parameter. This list is the
// one source: the element observes it, and the docs table is tied to it.
export const ATTRS = ["name", "source", "multiple", "max", "min", "required", "placeholder", "value", "allow-custom", "disabled", "readonly", "limit", "depends"];
// Attributes every element may have, also never a parameter.
const GLOBAL_ATTRS = ["class", "id", "style", "hidden", "title", "lang", "dir", "slot", "role", "tabindex"];
const PICKER_OWN = new Set([...ATTRS, ...GLOBAL_ATTRS]);
// The attributes of a <kigumi-picker-source> that are its own, never a
// parameter of its source: which source, and what to call it.
export const SOURCE_ATTRS = ["name", "source", "label"];
const SOURCE_OWN = new Set([...SOURCE_ATTRS, ...GLOBAL_ATTRS]);

// How long one source of several may take to answer, in milliseconds.
export const SOURCE_TIMEOUT = 5000;
const PICKER_DELAY = 150;
const DEPENDS_DELAY = 250;
const DEFAULT_LIMIT = 8;
const DEFAULT_MAX = 10;
const MAX_MAX = 50;
const RECENT_MAX = 8;
const SOURCE_RE = /^([a-z0-9][a-z0-9-]*)\/([a-z0-9][a-z0-9-]*)$/;
const SVG_NS = "http://www.w3.org/2000/svg";

// The built-in kinds' icons, from icons.svg, in one place. A suggestion
// whose group names one of these (case does not matter, nor a final "s")
// gets its icon; others get none.
const KIND_ICONS = {
  user: "user",
  group: "users",
  serviceaccount: "key",
  component: "box",
  instance: "box",
  system: "layers",
  api: "braces",
  resource: "database",
  domain: "cloud",
  environment: "server",
  documentation: "book",
  template: "file",
  location: "link",
};

// The badge tones the contract has, as the kit's tone classes.
const TONES = { info: "k-tone-info", ok: "k-tone-ok", warn: "k-tone-warning", danger: "k-tone-danger" };

// ---- pure helpers ----

// fill puts values into a string of the table: "{n}" and the like.
export function fill(text, values) {
  return text.replace(/\{(\w+)\}/g, (_, k) => String(values[k] ?? ""));
}

function plural(forms, n) {
  return fill(n === 1 ? forms.one : forms.other, { n });
}

// parseValues splits a comma-separated value into its refs: trimmed, none
// empty, none twice.
export function parseValues(s) {
  const out = [];
  for (const part of String(s ?? "").split(",")) {
    const v = part.trim();
    if (v && !out.includes(v)) out.push(v);
  }
  return out;
}

export const joinValues = (values) => values.join(",");

// clampInt reads an attribute as a whole number in [lo, hi], or fallback.
export function clampInt(raw, lo, hi, fallback) {
  const n = Number.parseInt(raw ?? "", 10);
  return Number.isFinite(n) ? Math.min(hi, Math.max(lo, n)) : fallback;
}

// markParts splits text into [{text, hit}] so that the words of q, found
// anywhere in it without regard to case, are the hits. It returns the text
// as it was, so rebuilding it from text nodes loses nothing.
export function markParts(text, q) {
  const lower = text.toLowerCase();
  const ranges = [];
  for (const word of String(q ?? "").toLowerCase().split(/\s+/).filter(Boolean)) {
    const at = lower.indexOf(word);
    if (at >= 0) ranges.push([at, at + word.length]);
  }
  ranges.sort((a, b) => a[0] - b[0]);
  const merged = [];
  for (const r of ranges) {
    const last = merged[merged.length - 1];
    if (last && r[0] <= last[1]) last[1] = Math.max(last[1], r[1]);
    else merged.push([...r]);
  }
  const parts = [];
  let from = 0;
  for (const [a, b] of merged) {
    if (a > from) parts.push({ text: text.slice(from, a), hit: false });
    parts.push({ text: text.slice(a, b), hit: true });
    from = b;
  }
  if (from < text.length || !parts.length) parts.push({ text: text.slice(from), hit: false });
  return parts;
}

// kindIcon is the icon name for a group that names a built-in kind, or "".
export function kindIcon(group) {
  const g = String(group ?? "").toLowerCase();
  return KIND_ICONS[g] ?? KIND_ICONS[g.replace(/s$/, "")] ?? "";
}

// shownName is a chosen value's label, with its namespace when it is an
// entity outside the default one: payments and shop may each have a "Dev".
export function shownName(value, label) {
  const name = /^[a-z][a-z0-9.-]*:([^/\s]+\/[^/\s]+)$/.exec(value)?.[1];
  return !name || name.startsWith("default/") || label.includes(name) ? label : `${label} (${name})`;
}

// safeHref is href when it is a path or an http(s) URL, as the contract
// says, and not a protocol-relative one; else "".
export function safeHref(href) {
  return typeof href === "string" && /^(\/(?![\/\\])|https?:\/\/)/.test(href) ? href : "";
}

// recentsKey is where one picker's recent values are kept for one user: by
// its name or source and parameters, so a picker narrowed to one kind never
// offers what another kind chose.
export function recentsKey(sub, target, params) {
  return `kigumi.picker.recent:${sub}:${target}?${sortedParams(params)}`;
}

function sortedParams(params) {
  return new URLSearchParams([...params].sort((a, b) => (a[0] + a[1] < b[0] + b[1] ? -1 : 1)));
}

// sourcesKey is the {id, params} that recents are kept under for a picker's
// sources ({id, params} each): one source's own, so one source keeps what it
// kept alone; several, the sorted set of them all, so the order they are
// written in does not matter.
export function sourcesKey(sources) {
  if (sources.length === 1) return { id: sources[0].id, params: sources[0].params };
  const parts = sources.map((s) => `${s.id}?${sortedParams(s.params)}`).sort();
  return { id: `sources:${parts.join("|")}`, params: new URLSearchParams() };
}

// mergeSections draws the answers of the sources, in the order given, as
// parts to list in that order: {kind: "rows", title, items, source} for a
// group of one source's rows, {kind: "notice", text, source} for a source
// that has no row to show and a sentence, and {kind: "unavailable", label,
// source} after the rows (if any) of one that failed. answers are {label,
// heading, items, notice, failed} per source: label is what a failure names,
// heading what its rows without a group are listed under. Each source's rows
// keep its own order (the rank is the provider's) and are listed under their
// group, else the heading, else other, but only when there is more than one
// section, counting lead, the sections drawn before these (recents): one
// section needs no heading. Values in hide (chosen, or listed in recents) are
// left out.
export function mergeSections(answers, { hide = new Set(), lead = 0, other = "" } = {}) {
  const parts = [];
  answers.forEach((a, source) => {
    if (!a) return;
    const byGroup = new Map();
    for (const it of a.items ?? []) {
      if (hide.has(it.value)) continue;
      const g = typeof it.group === "string" ? it.group : "";
      if (!byGroup.has(g)) byGroup.set(g, []);
      byGroup.get(g).push(it);
    }
    for (const [group, items] of byGroup) parts.push({ kind: "rows", title: group || a.heading || other, items, source });
    if (!byGroup.size && a.notice) parts.push({ kind: "notice", text: a.notice, source });
    if (a.failed) parts.push({ kind: "unavailable", label: a.label, source });
  });
  const headed = lead + parts.filter((p) => p.kind === "rows").length > 1;
  if (!headed) for (const p of parts) if (p.kind === "rows") p.title = "";
  return { parts, headed };
}

// starredRows are the rows the sources mark starred, which the provider
// lists first as the user's: {item, source} in the order the sources are
// written, each source's in its own order, once each and none in hide. They
// are drawn first, under Starred, before the recents, and the other sections
// leave them out.
export function starredRows(answers, hide = new Set()) {
  const out = [];
  const seen = new Set(hide);
  answers.forEach((a, source) => {
    for (const it of a?.items ?? []) {
      if (it.starred !== true || seen.has(it.value)) continue;
      seen.add(it.value);
      out.push({ item: it, source });
    }
  });
  return out;
}

// lookupMerge names values from several sources' lookups: maps holds, per
// source, a Map of value to item (a missing one is {value, missing: true}),
// or null for one that did not answer. order is the indexes of the sources
// to prefer, first first: the first that has the value not missing names it;
// it is missing only when every source that has it says so; one no source
// mentions is not in the result.
export function lookupMerge(order, maps) {
  const out = new Map();
  for (const i of order) {
    for (const [v, it] of maps[i] ?? []) {
      if (!it.missing) {
        if (!out.has(v) || out.get(v).missing) out.set(v, it);
      } else if (!out.has(v)) out.set(v, it);
    }
  }
  return out;
}

// fetchSource makes one source's GET (get(href, signal) -> Promise<Response>)
// and reads its JSON, within timeout milliseconds (none when 0), or until
// signal aborts. It answers {ok: true, body}, or {ok: false, status?, res?,
// timedOut?, aborted?}: aborted when signal did, which is not the source's
// failing. The clock is injectable, for a test.
export async function fetchSource(get, href, signal, { timeout = SOURCE_TIMEOUT, setTimer = setTimeout, clearTimer = clearTimeout } = {}) {
  const ac = new AbortController();
  const stop = () => ac.abort();
  if (signal?.aborted) ac.abort();
  else signal?.addEventListener("abort", stop, { once: true });
  let timedOut = false;
  const timer = timeout > 0 ? setTimer(() => {
    timedOut = true;
    ac.abort();
  }, timeout) : null;
  // Raced, so that a transport that ignores its signal is let go too.
  const gone = new Promise((_, reject) => {
    if (ac.signal.aborted) reject(new Error("aborted"));
    else ac.signal.addEventListener("abort", () => reject(new Error("aborted")), { once: true });
  });
  gone.catch(() => {});
  try {
    return await Promise.race([
      gone,
      (async () => {
        const res = await get(href, ac.signal);
        if (!res.ok) return { ok: false, status: res.status, res };
        return { ok: true, body: await res.json() };
      })(),
    ]);
  } catch {
    return { ok: false, timedOut, aborted: !!signal?.aborted };
  } finally {
    if (timer !== null) clearTimer(timer);
    signal?.removeEventListener("abort", stop);
  }
}

// pushRecent puts v first in a list of recent values, once, at most RECENT_MAX.
export function pushRecent(list, v) {
  return [v, ...list.filter((x) => x !== v)].slice(0, RECENT_MAX);
}

// dependNames reads the depends attribute: the names it lists, once each.
export function dependNames(attr) {
  return [...new Set(String(attr ?? "").split(/\s+/).filter(Boolean))];
}

// dependValues are the `NAME=value` pairs of the controls names, read with
// read(name), which answers a control's value, or nothing for one that is
// not there: that is sent as empty, as an empty one is, so the provider can
// tell it has no value yet.
export function dependValues(names, read) {
  return names.map((name) => `${name}=${String(read(name) ?? "")}`);
}

// recentList is v as a list of recent values: the non-empty strings in it,
// at most RECENT_MAX, or none when it is no list.
function recentList(v) {
  return Array.isArray(v) ? v.filter((x) => typeof x === "string" && x).slice(0, RECENT_MAX) : [];
}

// ---- the transport ----

// Everything the picker takes from outside the element goes through one
// transport, so that a page where the usual means do not exist can supply
// its own with configurePicker (a sandboxed frame has no cookies, no
// storage of its own and a sprite it cannot reach). The default is what a
// page of the shell does. It is the only place that talks to the network,
// the shell's user or the browser's storage; a test keeps it so.
//
//   get(path, signal)      -> Promise<Response>, a GET as the signed-in user
//   sub()                  -> Promise<string>, the user's ref, "" for none
//   recents.read(key)      -> Promise<string[]>
//   recents.write(key, v)  -> Promise<void>
//   icons                  the URL of the icon sprite; "" when it is inline
//                          in the document, so that a link is just #i-name

// ---- the default transport (start) ----
const defaultTransport = {
  get: (path, signal) => fetch(path, { credentials: "same-origin", headers: { Accept: "application/json" }, signal }),
  async sub() {
    try {
      const user = await document.querySelector("kigumi-shell")?.user;
      return user && !user.guest && typeof user.sub === "string" ? user.sub : "";
    } catch {
      return "";
    }
  },
  recents: {
    async read(key) {
      try {
        return JSON.parse(localStorage.getItem(key) ?? "[]");
      } catch {
        return [];
      }
    },
    async write(key, list) {
      try {
        localStorage.setItem(key, JSON.stringify(list));
      } catch {
        // Storage blocked or full: recents are a convenience.
      }
    },
  },
  icons: "/_kigumi/ui/icons.svg",
};
// ---- the default transport (end) ----

let transport = defaultTransport;
let namedPickers = null; // promise of name -> {source, params}, fetched once per page

// configurePicker replaces parts of the transport: the keys it names, and
// no others, so a missing one keeps the default. It is for the sandbox that
// runs extensions (catalog's sandbox.js); a plugin's page does not call it.
export function configurePicker(t) {
  const next = { ...transport, recents: { ...transport.recents } };
  if (typeof t?.get === "function") next.get = t.get;
  if (typeof t?.sub === "function") next.sub = t.sub;
  if (typeof t?.recents?.read === "function") next.recents.read = t.recents.read;
  if (typeof t?.recents?.write === "function") next.recents.write = t.recents.write;
  if (typeof t?.icons === "string") next.icons = t.icons;
  transport = next;
  namedPickers = null;
  createHrefs.clear();
}

// readRecents is the recent values kept under key, whatever the transport
// answers: a list of at most RECENT_MAX non-empty strings, or none.
export async function readRecents(key) {
  try {
    return recentList(await transport.recents.read(key));
  } catch {
    return [];
  }
}

async function writeRecents(key, list) {
  try {
    await transport.recents.write(key, list);
  } catch {
    // Recents are a convenience.
  }
}

// ---- DOM helpers ----

// h builds an element. Strings among children become text nodes, never HTML.
// errorCode is the code of an error answer, such as picker_not_found, or "".
async function errorCode(res) {
  try {
    const body = await res.clone().json();
    return typeof body?.code === "string" ? body.code : typeof body?.error?.code === "string" ? body.error.code : "";
  } catch {
    return "";
  }
}

function h(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? "" : String(v));
  }
  el.append(...children.filter((c) => c != null && c !== false));
  return el;
}

function icon(name) {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("class", "k-picker-icon");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("viewBox", "0 0 24 24");
  const use = document.createElementNS(SVG_NS, "use");
  use.setAttribute("href", `${transport.icons}#i-${name}`);
  svg.append(use);
  return svg;
}

// marked is text with the words of q in <mark>, as text nodes.
function marked(text, q) {
  return markParts(text, q).map((p) => (p.hit ? h("mark", {}, p.text) : p.text));
}

// ---- state shared by all pickers on the page ----

let pickerIDs = 0;
const missingSources = new Set(); // sources core said are not there or not allowed
const noLookup = new Set(); // sources that answered no to lookup

// loadNamedPickers is the named pickers kigumi.yml maps, as a Map of name to
// picker, asked for once; an answer that is not one gives none.
export function loadNamedPickers() {
  namedPickers ??= Promise.resolve()
    .then(() => transport.get("/_kigumi/pickers"))
    .then((res) => (res.ok ? res.json() : { items: [] }))
    .then((body) => new Map((Array.isArray(body?.items) ? body.items : [])
      .filter((p) => typeof p?.name === "string" && typeof p.source === "string")
      .map((p) => [p.name, p])))
    .catch(() => new Map());
  return namedPickers;
}

// sourceTarget is the picker an element's attributes ([[name, value], ...])
// ask for, {source, params, id}, or null without a usable one: an unknown
// name, or both name and source. own is the set of attribute names that are
// the element's and not parameters.
export async function sourceTarget(attrs, own) {
  const get = (n) => attrs.find(([k]) => k === n)?.[1] ?? null;
  const name = get("name");
  if (name !== null) {
    if (get("source") !== null) {
      console.warn("kigumi-picker: set name or source, not both");
      return null;
    }
    const p = (await loadNamedPickers()).get(name);
    if (!p) return null;
    const params = new URLSearchParams();
    for (const [k, v] of Object.entries(p.params || {})) {
      if (Array.isArray(v)) params.set(k, v.join(","));
    }
    return { source: p.source, params, id: `name:${name}` };
  }
  const params = new URLSearchParams();
  for (const [k, v] of attrs) {
    if (!own.has(k) && !k.startsWith("data-") && !k.startsWith("aria-")) params.set(k, v);
  }
  const source = get("source") || "";
  return { source, params, id: `source:${source}` };
}

// currentSub is the signed-in user's ref, or "" when there is none to tell:
// recents are kept per user, and for nobody otherwise.
export async function currentSub() {
  try {
    const sub = await transport.sub();
    return typeof sub === "string" ? sub : "";
  } catch {
    return "";
  }
}

// ---- the "Create new" link ----

const createHrefs = new Map(); // plugin -> promise of picker id -> createHref

// createHrefOf is the createHref the picker source (plugin/id) lists, safe to
// open, or "": it is asked once per plugin, and an answer that is not a
// listing gives none.
export function createHrefOf(source) {
  const m = SOURCE_RE.exec(source);
  if (!m) return Promise.resolve("");
  if (!createHrefs.has(m[1])) {
    createHrefs.set(m[1], Promise.resolve()
      .then(() => transport.get(`/api/_cap/picker.v1@${m[1]}/pickers`))
      .then((res) => (res.ok ? res.json() : { items: [] }))
      .then((body) => new Map((Array.isArray(body?.items) ? body.items : []).map((p) => [p?.id, safeHref(p?.createHref)])))
      .catch(() => new Map()));
  }
  return createHrefs.get(m[1]).then((ids) => ids.get(m[2]) || "");
}

// wantsCreate says the link is offered for what was typed: nothing is
// suggested, or something is typed and no suggestion is named so.
export function wantsCreate(q, items) {
  const t = String(q ?? "").trim().toLowerCase();
  return items.length === 0 || (t !== "" && !items.some((it) => String(it.label).toLowerCase() === t || String(it.value).toLowerCase() === t));
}

// CreateLink is the link after the suggestions that opens createHref in a
// new tab. It is no option: the arrow keys never reach it, Tab does. It sits
// in the popup under the list, or, when the popup has no rows, under the box.
class CreateLink {
  #host;
  #pop;
  #a = h("a", { class: "k-picker-create", target: "_blank", rel: "noopener noreferrer", hidden: true }, STRINGS.createNew);
  #seq = 0;

  constructor(host, pop) {
    this.#host = host;
    this.#pop = pop;
    // A mouse press must not blur the box, which closes the list.
    this.#a.addEventListener("mousedown", (e) => e.preventDefault());
    host.addEventListener("focusout", (e) => {
      if (!host.contains(e.relatedTarget)) this.hide();
    });
    host.addEventListener("keydown", (e) => {
      if (e.key === "Escape") this.hide();
    });
    host.append(this.#a);
  }

  hide() {
    this.#seq++;
    this.#a.hidden = true;
  }

  // sync shows the link for q, given the items offered, going where the
  // first of sources (in the order they are written) that lists one says.
  async sync(sources, q, items) {
    const seq = ++this.#seq;
    const href = wantsCreate(q, items) ? (await Promise.all(sources.map(createHrefOf))).find(Boolean) ?? "" : "";
    if (seq !== this.#seq) return;
    if (!href) {
      this.#a.hidden = true;
      return;
    }
    this.#a.href = href;
    (this.#pop.hidden ? this.#host : this.#pop).append(this.#a);
    this.#a.hidden = false;
  }
}

const validItem = (it) => typeof it?.value === "string" && it.value && typeof it.label === "string";

// ---- the element ----

class KigumiPicker extends (globalThis.HTMLElement ?? class {}) {
  static observedAttributes = ATTRS;

  #input = null; // the page's input: the value (hidden when multiple)
  #box = null; // the text box: the input itself, or a new one when multiple
  #field = null;
  #chips = null;
  #pop = null;
  #list = null;
  #create = null; // the "Create new" link
  #preview = null;
  #status = null;
  #id = "";
  #values = []; // the chosen values, when multiple
  #info = new Map(); // value -> {label, description?, missing?}
  #offered = { recent: [], answers: [], q: "" }; // the last answer: recents, and per source {items, next, notice, failed}
  #kids = []; // the <kigumi-picker-source> children's attributes, read when connected
  #origin = new Map(); // value -> index of the source it was shown or picked from
  #from = new WeakMap(); // row -> index of its source
  #rows = []; // what the list shows, in order: suggestions and the load more row
  #active = -1;
  #timer = 0;
  #dependTimer = 0;
  #abort = null;
  #focused = false;
  #sub = null; // promise of the user's ref
  #initial = "";
  #placeholder = ""; // the page's, shown while nothing is chosen
  #disabled = false; // whether this element disabled a single value's input
  #display = null; // a single value's label, drawn over the input while it has no focus
  #typed = false; // whether a single value is what the user typed, not picked or set

  get #multiple() {
    return this.hasAttribute("multiple");
  }

  get #max() {
    return this.#multiple ? clampInt(this.getAttribute("max"), 1, MAX_MAX, DEFAULT_MAX) : 1;
  }

  get #locked() {
    return this.hasAttribute("disabled") || this.hasAttribute("readonly");
  }

  /** The chosen values: one string, comma-separated when multiple. */
  get value() {
    return this.#input ? this.#input.value : (this.getAttribute("value") ?? "");
  }

  set value(v) {
    if (this.#input) this.#setValue(String(v ?? ""), false);
    else this.setAttribute("value", String(v ?? ""));
  }

  connectedCallback() {
    const input = this.querySelector("input");
    if (!input || this.#input) return;
    this.#input = input;
    this.#id = `k-picker-${++pickerIDs}`;
    this.#initial = this.getAttribute("value") ?? input.value;
    this.#kids = [...this.children].filter((c) => c.localName === "kigumi-picker-source").map((c) => ({
      attrs: [...c.attributes].map((a) => [a.name, a.value]),
    }));
    if (this.#kids.length && (this.hasAttribute("name") || this.hasAttribute("source"))) {
      console.warn("kigumi-picker: with <kigumi-picker-source> children, name and source of the picker are ignored");
    }
    this.#list = h("ul", { id: this.#id, role: "listbox", class: "k-picker-list" });
    this.#preview = h("div", { id: `${this.#id}-preview`, class: "k-picker-preview", hidden: true });
    this.#pop = h("div", { class: "k-picker-pop", hidden: true }, this.#list, this.#preview);
    this.#status = h("p", { class: "k-sr", role: "status" });
    if (this.#multiple) this.#buildMultiple();
    else this.#buildSingle();
    this.append(this.#pop, this.#status);
    const box = this.#box;
    box.setAttribute("role", "combobox");
    box.setAttribute("aria-autocomplete", "list");
    box.setAttribute("aria-haspopup", "listbox");
    box.setAttribute("aria-expanded", "false");
    box.setAttribute("aria-controls", this.#id);
    box.setAttribute("autocomplete", "off");
    box.addEventListener("input", this.#onInput);
    box.addEventListener("keydown", this.#onKey);
    box.addEventListener("focus", this.#onFocus);
    box.addEventListener("click", this.#onBoxClick);
    box.addEventListener("blur", this.#onBlur);
    // Keep the focus in the box while an option is clicked.
    this.#pop.addEventListener("pointerdown", (e) => e.preventDefault());
    this.#pop.addEventListener("click", this.#onClick);
    this.#list.addEventListener("mouseover", this.#onHover);
    input.form?.addEventListener("reset", this.#onReset);
    this.#scope.addEventListener("input", this.#onDepend);
    this.#scope.addEventListener("change", this.#onDepend);
    if (this.hasAttribute("name") || this.#kids.some((k) => k.attrs.some(([n]) => n === "name"))) loadNamedPickers();
    this.#setValue(this.#initial, false);
    this.#sync();
  }

  disconnectedCallback() {
    clearTimeout(this.#timer);
    this.#abort?.abort();
    this.#input?.form?.removeEventListener("reset", this.#onReset);
    if (this.#input) {
      this.#scope.removeEventListener("input", this.#onDepend);
      this.#scope.removeEventListener("change", this.#onDepend);
    }
    clearTimeout(this.#dependTimer);
  }

  attributeChangedCallback(name, was, now) {
    if (!this.#input) return;
    if (name === "value" && was !== now) this.#setValue(now ?? "", false);
    this.#sync();
  }

  // #buildMultiple turns the page's input into the value holder and makes
  // the text box, with the chips, in its place. The input's id, label and
  // classes go to the box, so the page's label and styles still apply.
  #buildMultiple() {
    const input = this.#input;
    const box = h("input", { type: "text", class: input.className });
    for (const a of ["id", "aria-label", "aria-labelledby", "aria-describedby", "placeholder", "size"]) {
      if (input.hasAttribute(a)) box.setAttribute(a, input.getAttribute(a));
    }
    input.removeAttribute("id");
    input.removeAttribute("aria-label");
    input.removeAttribute("aria-labelledby");
    input.removeAttribute("aria-describedby");
    input.removeAttribute("required");
    input.setAttribute("type", "hidden");
    this.#chips = h("ul", { class: "k-picker-chips", "aria-label": STRINGS.chosen });
    this.#chips.addEventListener("keydown", this.#onChipKey);
    this.#chips.addEventListener("click", this.#onChipClick);
    this.#field = h("div", { class: "k-picker-field" }, this.#chips, box);
    // The box's own input and change events are not the value's.
    for (const ev of ["input", "change"]) box.addEventListener(ev, (e) => e.stopPropagation());
    this.#field.addEventListener("click", (e) => {
      if (e.target === this.#field) box.focus();
    });
    input.after(this.#field);
    this.#box = box;
    this.#placeholder = box.getAttribute("placeholder") ?? "";
  }

  // #buildSingle keeps the page's input as the box and the value, and adds
  // the label drawn over it: the input holds a ref, which forms send, while
  // a person reads the name. A page that sets input.value is seen too, so
  // its value is named as well.
  #buildSingle() {
    const input = this.#input;
    this.#box = input;
    this.#display = h("span", { id: `${this.#id}-display`, class: "k-picker-display", "aria-hidden": "true", hidden: true });
    input.after(this.#display);
    const describedBy = input.getAttribute("aria-describedby");
    input.setAttribute("aria-describedby", describedBy ? `${describedBy} ${this.#display.id}` : this.#display.id);
    const native = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value");
    Object.defineProperty(input, "value", {
      configurable: true,
      get() {
        return native.get.call(this);
      },
      set: (v) => {
        native.set.call(input, v);
        this.#typed = false;
        this.#showLabel();
      },
    });
  }

  // #showLabel draws a single value's label over the input while it has no
  // focus, or always when the picker is locked, as nothing can be typed
  // there: the name of a picked or set value, or the value marked missing
  // when it does not exist or the user may not see it. What the user typed
  // is shown as typed, and a value nothing is known of yet is looked up.
  #showLabel() {
    const d = this.#display;
    if (!d) return;
    const v = this.#input.value.trim();
    const info = this.#info.get(v);
    const hide = () => {
      d.hidden = true;
      this.#input.classList.remove("k-picker-labelled");
    };
    if ((this.#focused && !this.#locked) || !v || this.#typed) return hide();
    if (!info) {
      hide();
      this.#lookupMissingInfo([v]);
      return;
    }
    if (!info.missing && !info.disabled && !info.limited && (!info.label || info.label === v)) return hide();
    d.replaceChildren(...[
      h("span", { class: "k-picker-display-label" }, info.missing ? v : shownName(v, info.label)),
      info.missing ? h("span", { class: "k-picker-chip-note", title: STRINGS.missingWhy }, STRINGS.missing) : null,
      info.disabled ? h("span", { class: "k-picker-chip-note", title: info.disabled }, STRINGS.notAllowed) : null,
      info.limited ? h("span", { class: "k-picker-chip-note", title: STRINGS.limitedWhy }, STRINGS.limited) : null,
    ].filter(Boolean));
    const box = this.#input;
    Object.assign(d.style, { left: `${box.offsetLeft}px`, top: `${box.offsetTop}px`, width: `${box.offsetWidth}px`, height: `${box.offsetHeight}px` });
    const cs = getComputedStyle(box);
    d.style.paddingLeft = `calc(${cs.paddingLeft} + ${cs.borderLeftWidth})`;
    d.style.paddingRight = `calc(${cs.paddingRight} + ${cs.borderRightWidth})`;
    d.hidden = false;
    box.classList.add("k-picker-labelled");
  }

  // #sync applies the attributes to the controls.
  #sync() {
    const box = this.#box;
    const locked = this.#locked;
    const own = this.getAttribute("placeholder");
    if (own !== null) this.#placeholder = own;
    if (this.#multiple) {
      box.disabled = this.hasAttribute("disabled");
      this.#input.disabled = this.hasAttribute("disabled");
    } else if (this.hasAttribute("disabled") !== this.#disabled) {
      this.#disabled = this.hasAttribute("disabled");
      box.disabled = this.#disabled;
    }
    box.readOnly = this.hasAttribute("readonly") || this.#full();
    if (this.hasAttribute("required") && !this.#multiple) box.required = true;
    if (this.#multiple) {
      box.placeholder = locked ? "" : this.#full() ? fill(STRINGS.atMost, { n: this.#max }) : this.#values.length ? STRINGS.placeholderMore : this.#placeholder;
    } else if (own !== null) {
      box.placeholder = own;
    }
    if (locked) this.#close();
    this.#drawChips();
    this.#validate();
  }

  #full() {
    return this.#multiple && this.#values.length >= this.#max;
  }

  // #validate says what a required, min or max the value breaks, on the
  // text box, which the form checks (the hidden input cannot).
  #validate() {
    if (!this.#multiple) return;
    const n = this.#values.length;
    const min = clampInt(this.getAttribute("min"), 0, this.#max, 0);
    let msg = "";
    if (n < Math.max(min, this.hasAttribute("required") ? 1 : 0)) {
      msg = min > 1 ? fill(STRINGS.chooseAtLeast, { n: min }) : STRINGS.chooseOne;
    } else if (n > this.#max) {
      msg = fill(STRINGS.chooseAtMost, { n: this.#max });
    }
    this.#box.setCustomValidity(msg);
  }

  // ---- values ----

  // #setValue takes a value from the page or the first one: it replaces the
  // chosen values (or the input's text) without events, unless emit.
  #setValue(raw, emit) {
    if (this.#multiple) {
      this.#values = parseValues(raw);
      this.#commit(emit, false);
      this.#lookupMissingInfo(this.#values);
    } else {
      this.#input.value = raw;
      if (emit) this.#fire(false);
    }
  }

  // #commit writes the chosen values to the input, redraws, and fires input
  // and change on the input when emit.
  #commit(emit, pick) {
    this.#input.value = joinValues(this.#values);
    this.#sync();
    if (emit) this.#fire(pick);
  }

  #fire(pick) {
    this.#input.dispatchEvent(new CustomEvent("input", { bubbles: true, detail: pick ? { kigumiPick: true } : undefined }));
    this.#input.dispatchEvent(new Event("change", { bubbles: true }));
  }

  #label(value) {
    return shownName(value, this.#info.get(value)?.label || value);
  }

  #drawChips() {
    if (!this.#chips) return;
    const locked = this.#locked;
    this.#chips.hidden = this.#values.length === 0;
    this.#chips.replaceChildren(...this.#values.map((value) => {
      const info = this.#info.get(value);
      const label = this.#label(value);
      const bad = info?.missing || info?.disabled;
      return h("li", { class: `k-picker-chip${bad ? " k-picker-chip-missing" : ""}`, tabindex: -1, "data-value": value, title: info?.missing ? STRINGS.missingWhy : info?.disabled || value },
        h("span", { class: "k-picker-chip-label" }, label),
        info?.missing ? h("span", { class: "k-picker-chip-note" }, STRINGS.missing) : null,
        info?.disabled ? h("span", { class: "k-picker-chip-note" }, STRINGS.notAllowed) : null,
        info?.limited ? h("span", { class: "k-picker-chip-note", title: STRINGS.limitedWhy }, STRINGS.limited) : null,
        locked ? null : h("button", { type: "button", class: "k-picker-chip-remove", tabindex: -1, "aria-label": fill(STRINGS.remove, { label }) }, "×"));
    }));
  }

  // #add takes a value as chosen, with what is known of it.
  #add(value, info) {
    value = value.trim();
    if (!value || value.includes(",") || this.#values.includes(value)) return false;
    if (this.#full()) {
      this.#announce(fill(STRINGS.full, { n: this.#max }));
      return false;
    }
    if (info) this.#info.set(value, info);
    this.#values.push(value);
    this.#commit(true, !!info);
    return true;
  }

  #remove(value) {
    if (!this.#values.includes(value)) return;
    this.#values = this.#values.filter((v) => v !== value);
    this.#commit(true, false);
    this.#announce(fill(STRINGS.removed, { label: this.#label(value) }));
    this.dispatchEvent(new CustomEvent("kigumi:remove", { bubbles: true, detail: { value } }));
    // The one taken out is offered again in an open list.
    if (!this.#pop.hidden) this.#render();
  }

  #onReset = () => {
    setTimeout(() => {
      this.#setValue(this.#initial, false);
      this.#sync();
    });
  };

  // ---- what it depends on ----

  // #onDepend notices a control named by depends change, and, after a pause,
  // asks again what is offered. The picker's own value is never one it
  // depends on, so a pick does not start it.
  #onDepend = (e) => {
    const name = e.target?.name;
    if (!name || e.target === this.#input || !dependNames(this.getAttribute("depends")).includes(name)) return;
    clearTimeout(this.#dependTimer);
    this.#dependTimer = setTimeout(() => this.#revalidate(), DEPENDS_DELAY);
  };

  // #revalidate looks up the chosen values with the form's values as they are
  // now, removes those no longer offered (missing, or not allowed), says so,
  // and, when the box has the focus, searches again.
  async #revalidate() {
    const chosen = this.#multiple ? [...this.#values] : parseValues(this.#input.value);
    if (chosen.length) {
      const got = await this.#lookup(chosen);
      if (got && this.isConnected) {
        // The form may have changed again while the answer was coming.
        const gone = chosen.filter((v) => {
          const it = got.get(v);
          return it && (it.missing || typeof it.disabled === "string");
        });
        const same = this.#multiple ? gone.every((v) => this.#values.includes(v)) : this.#input.value.trim() === chosen[0];
        if (gone.length && same) this.#dropped(gone);
        for (const [v, it] of got) if (!gone.includes(v)) this.#info.set(v, infoOf(it));
      }
    }
    if (this.#focused && !this.#locked) this.#search(this.#focusText());
  }

  // #dropped takes values out that are no longer offered, as the user
  // removing them would, and tells the user why.
  #dropped(gone) {
    const labels = gone.map((v) => fill(STRINGS.removedWhy, { label: this.#label(v) }));
    if (this.#multiple) {
      this.#values = this.#values.filter((v) => !gone.includes(v));
      this.#commit(true, false);
    } else {
      this.#input.value = "";
      this.#fire(false);
    }
    this.#announce(labels.join(". "));
    for (const value of gone) this.dispatchEvent(new CustomEvent("kigumi:remove", { bubbles: true, detail: { value } }));
    if (!this.#pop.hidden) this.#render();
  }

  // ---- the picker to ask ----

  // #sources are the pickers to ask, one per child, or the element's own
  // alone: {label, heading, t}, t being the picker ({source, params, id}) or
  // null without a usable one. label is what a failure names, heading what
  // the source's rows without a group are listed under (only a label given).
  async #sources() {
    if (!this.#kids.length) {
      const attrs = [...this.attributes].map((a) => [a.name, a.value]);
      const t = await sourceTarget(attrs, PICKER_OWN);
      return [{ label: t?.source || this.getAttribute("name") || "", heading: "", t }];
    }
    return Promise.all(this.#kids.map(async ({ attrs }) => {
      const t = await sourceTarget(attrs, SOURCE_OWN);
      const label = attrs.find(([n]) => n === "label")?.[1] ?? "";
      const own = attrs.find(([n]) => n === "name" || n === "source")?.[1] ?? "";
      return { label: label || own, heading: label, t };
    }));
  }

  // #endpoint is the base path of a picker (a #sources t), with its
  // parameters, or null without a usable one.
  #endpoint(t) {
    const m = t && SOURCE_RE.exec(t.source);
    if (!m || missingSources.has(t.source)) return null;
    // The values are asked now, not kept: they go to every request but are
    // not part of what recents are kept under.
    return { ...t, values: this.#dependValues(), base: `/api/_cap/picker.v1@${m[1]}/pickers/${m[2]}` };
  }

  // #endpoints are the sources, each with its endpoint (null when it has
  // none to ask).
  async #endpoints() {
    return (await this.#sources()).map((s) => ({ ...s, ep: this.#endpoint(s.t) }));
  }

  // #scope is where the controls named by depends are: the closest form, or
  // the document.
  get #scope() {
    return this.#input?.form ?? document;
  }

  // #dependValues are the values of the controls depends names, as
  // `NAME=value`.
  #dependValues() {
    return dependValues(dependNames(this.getAttribute("depends")), (name) => this.#control(name)?.value);
  }

  // #control is the form control a name in depends names.
  #control(name) {
    const scope = this.#scope;
    const c = scope.elements ? scope.elements.namedItem(name) : document.getElementsByName(name)[0];
    return c instanceof RadioNodeList ? c[0] : c;
  }

  // #labelOf is what the page calls the control a name in depends names: its
  // label, else its aria-label or data-label, else the name.
  #labelOf(name) {
    let c = this.#control(name);
    // A picker of several values keeps them in a hidden input: its text box
    // is the one labelled.
    if (c?.type === "hidden") c = c.closest("kigumi-picker")?.querySelector("input:not([type=hidden])") ?? c;
    const text = c?.labels?.[0]?.textContent || c?.getAttribute?.("aria-label") || c?.dataset?.label || "";
    return text.trim() || name;
  }

  // #waitingNotice says which fields to fill first, by the page's labels,
  // when the answer names them and they are ones this picker depends on;
  // else the picker's own sentence.
  #waitingNotice(body, notice) {
    const own = dependNames(this.getAttribute("depends"));
    const names = Array.isArray(body?.waiting) ? body.waiting.filter((n) => typeof n === "string" && own.includes(n)) : [];
    return names.length ? fill(STRINGS.chooseFirst, { fields: names.map((n) => this.#labelOf(n)).join(STRINGS.and) }) : notice;
  }

  #get(href, signal) {
    return transport.get(href, signal);
  }

  // ---- asking ----

  // #lookup names values through the pickers' lookup, as a Map of value to
  // item, or null when it cannot (no lookup, no picker, an error): the raw
  // values show then. With several sources all are asked, and the first one
  // in order that has the value (the one it was shown or picked from first)
  // names it.
  async #lookup(values, signal) {
    if (!values.length) return null;
    const sources = await this.#endpoints();
    const maps = await Promise.all(sources.map(async ({ ep }) => {
      if (!ep || noLookup.has(ep.source)) return null;
      // The picker's own parameters go too: a picker that depends on them,
      // such as one workflow field's, names nothing without them.
      const qs = new URLSearchParams(ep.params);
      for (const d of ep.values) qs.append("values", d);
      for (const v of values.slice(0, 50)) qs.append("value", v);
      const r = await fetchSource((href, sig) => this.#get(href, sig), `${ep.base}/values?${qs}`, signal, { timeout: sources.length > 1 ? SOURCE_TIMEOUT : 0 });
      const res = r.res;
      // A provider without lookup answers 404 or 405, and is not asked
      // again; picker_not_found is about these parameters, not lookup.
      if (res && (res.status === 405 || (res.status === 404 && (await errorCode(res)) !== "picker_not_found"))) noLookup.add(ep.source);
      if (res?.status === 403) missingSources.add(ep.source);
      if (!r.ok) return null;
      const out = new Map();
      for (const it of Array.isArray(r.body?.items) ? r.body.items : []) {
        if (typeof it?.value !== "string") continue;
        if (it.missing === true) out.set(it.value, { value: it.value, missing: true });
        else if (validItem(it)) out.set(it.value, it);
      }
      return out;
    }));
    if (maps.every((m) => m === null)) return null;
    const order = sources.map((_, i) => i);
    const out = lookupMerge(order, maps);
    for (const v of values) {
      const o = this.#origin.get(v);
      if (o !== undefined && o !== 0 && o < order.length) {
        const it = lookupMerge([o, ...order.filter((i) => i !== o)], maps).get(v);
        if (it) out.set(v, it);
      }
    }
    return out;
  }

  // #lookupMissingInfo names the chosen values nothing is known of yet.
  async #lookupMissingInfo(values) {
    const todo = values.filter((v) => !this.#info.has(v));
    if (!todo.length) return;
    const got = await this.#lookup(todo);
    if (!got) return;
    for (const [v, it] of got) this.#info.set(v, it.missing ? { missing: true } : infoOf(it));
    this.#drawChips();
    this.#showLabel();
  }

  async #recents(signal) {
    const sub = await (this.#sub ??= currentSub());
    if (!sub) return [];
    const key = await this.#recentsKey(sub);
    if (!key) return [];
    const values = (await readRecents(key)).filter((v) => !this.#chosen(v));
    if (!values.length) return [];
    // Every recent value is looked up, not only unnamed ones: the provider
    // answers the whole row (detail, badges, link) and the user's access
    // as it is now, so one since hidden or disabled is not offered as before.
    const got = await this.#lookup(values, signal);
    const out = [];
    for (const v of values) {
      const it = got?.get(v);
      // Gone, not the user's to see, or not offered or allowed here now: a
      // recent is a shortcut, and offers only what can be picked.
      if (it?.missing || typeof it?.disabled === "string") continue;
      if (it) out.push(it);
      else if (this.#info.get(v)?.label) out.push({ value: v, ...this.#info.get(v) });
      else out.push({ value: v, label: v });
    }
    return out;
  }

  // #recentsKey is where this picker's recents are kept for the user sub: by
  // all of its sources, usable now or not, or "" when it has none.
  async #recentsKey(sub) {
    const targets = (await this.#sources()).map((s) => s.t).filter(Boolean);
    if (!targets.length) return "";
    const { id, params } = sourcesKey(targets);
    return recentsKey(sub, id, params);
  }

  async #remember(value) {
    const sub = await (this.#sub ??= currentSub());
    const key = sub && (await this.#recentsKey(sub));
    if (!key) return;
    await writeRecents(key, pushRecent(await readRecents(key), value));
  }

  #chosen(value) {
    return this.#multiple && this.#values.includes(value);
  }

  // #search asks for the suggestions for q in every source, or, with more,
  // the next page of those that have one. Nothing on screen changes until the
  // answers are in, so the list does not flicker between searches.
  async #search(q, more = false) {
    this.#abort?.abort();
    const abort = (this.#abort = new AbortController());
    const sources = await this.#endpoints();
    if (abort.signal.aborted) return;
    // One source is the picker as it always was: it closes on a failure.
    const solo = sources.length === 1;
    if (solo && !sources[0].ep) {
      this.#close();
      return;
    }
    const was = more ? this.#offered.answers : [];
    const limit = String(clampInt(this.getAttribute("limit"), 1, 50, DEFAULT_LIMIT));
    const [got, rec] = await Promise.all([
      Promise.all(sources.map(async ({ ep }, i) => {
        if (more && !was[i]?.next) return null; // nothing more of this one
        if (!ep) return { ok: false };
        const params = new URLSearchParams(ep.params);
        for (const d of ep.values) params.append("values", d);
        params.set("q", q);
        params.set("limit", limit);
        if (more) params.set("cursor", was[i].next);
        const r = await fetchSource((href, sig) => this.#get(href, sig), `${ep.base}?${params}`, abort.signal, { timeout: solo ? 0 : SOURCE_TIMEOUT });
        if (r.status === 403 || r.status === 404) missingSources.add(ep.source);
        return r;
      })),
      q === "" && !more ? this.#recents(abort.signal) : [],
    ]);
    if (abort.signal.aborted) return;
    if (solo && got[0] && !got[0].ok) {
      this.#close();
      return;
    }
    // An answer for what is no longer asked, such as before more was typed, is dropped.
    if (!this.#focused || this.#focusText() !== q) return;
    const answers = sources.map((s, i) => {
      const r = got[i];
      if (r === null) return was[i];
      const prior = more && was[i] ? was[i] : { items: [] };
      if (!r.ok) return { ...prior, next: "", notice: "", failed: true, label: s.label, heading: s.heading };
      const items = (Array.isArray(r.body?.items) ? r.body.items : []).filter(validItem);
      const next = typeof r.body?.nextCursor === "string" ? r.body.nextCursor : "";
      // A sentence the picker gives to show in place of rows, such as why
      // there are none yet.
      const notice = this.#waitingNotice(r.body, typeof r.body?.notice === "string" ? r.body.notice : "");
      return { items: [...prior.items, ...items], next, notice, failed: false, label: s.label, heading: s.heading };
    });
    for (const it of [...rec, ...answers.flatMap((a) => a?.items ?? [])]) this.#info.set(it.value, infoOf(it));
    this.#offered = more ? { ...this.#offered, answers } : { recent: rec, answers, q };
    this.#render();
    (this.#create ??= new CreateLink(this, this.#pop)).sync(sources.map((s) => s.t?.source ?? ""), q, [...this.#offered.recent, ...answers.flatMap((a) => a?.items ?? [])]);
  }

  // #text is what has been typed, trimmed.
  #text() {
    return this.#box.value.trim();
  }

  // ---- the list ----

  // #render draws the last answer, less what is chosen, keeping the row
  // that was marked if it is still there: the starred rows (starredRows),
  // the recents that are not among them, then each source's other rows in
  // the order the sources are written (see mergeSections), with a line in
  // the place of a source that is unavailable or has a sentence to say.
  #render() {
    if (this.#locked) return;
    const was = this.#rows[this.#active];
    const { recent, answers, q } = this.#offered;
    const chosen = new Set(this.#multiple ? this.#values : []);
    const starred = starredRows(answers, chosen);
    const starredValues = new Set(starred.map((r) => r.item.value));
    const shown = recent.filter((it) => !chosen.has(it.value) && !starredValues.has(it.value));
    const hide = new Set([...starredValues, ...recent.map((it) => it.value), ...chosen]);
    // Headings tell sections apart, so there are none for one section, such
    // as a picker of one kind; with more, rows without a group get one too,
    // so none reads as part of the section drawn above it.
    const lead = (starred.length ? 1 : 0) + (shown.length ? 1 : 0);
    const { parts, headed } = mergeSections(answers, { hide, lead, other: STRINGS.other });
    const sections = [];
    if (starred.length) sections.push({ kind: "rows", title: headed ? STRINGS.starred : "", items: starred.map((r) => r.item), source: -1 });
    if (shown.length) sections.push({ kind: "rows", title: headed ? STRINGS.recent : "", items: shown, source: -1 });
    sections.push(...parts);
    const rowParts = sections.filter((p) => p.kind === "rows");
    this.#rows = rowParts.flatMap((p) => p.items);
    for (const p of rowParts) for (const it of p.items) if (p.source >= 0) this.#from.set(it, p.source);
    for (const r of starred) this.#from.set(r.item, r.source);
    if (answers.some((a) => a?.next) && !this.#full()) this.#rows.push({ more: true });
    const lines = parts.filter((p) => p.kind !== "rows").map((p) => (p.kind === "notice" ? p.text : fill(STRINGS.unavailable, { label: p.label })));
    if (!this.#rows.length) {
      this.#close();
      if (lines.length) this.#showNotice(lines);
      else this.#announce(STRINGS.none);
      return;
    }
    let i = 0;
    const nodes = sections.map((p) => {
      if (p.kind !== "rows") return this.#line(p.kind === "notice" ? p.text : fill(STRINGS.unavailable, { label: p.label }));
      const lis = p.items.map((it) => this.#row(it, i++, q));
      if (!p.title) return lis;
      const heading = `${this.#id}-g${i}`;
      return h("li", { role: "group", "aria-labelledby": heading, class: "k-picker-group" },
        h("span", { id: heading, class: "k-picker-group-title", role: "presentation" }, p.title),
        h("ul", { role: "presentation" }, ...lis));
    });
    if (this.#rows.at(-1)?.more) nodes.push(this.#moreRow(i));
    this.#list.replaceChildren(...nodes.flat());
    this.#pop.hidden = false;
    this.#align();
    this.#box.setAttribute("aria-expanded", "true");
    const keep = was ? this.#rows.findIndex((r) => r.value === was.value && !r.more === !was.more) : -1;
    this.#mark(keep, false);
    const n = this.#rows.filter((r) => !r.more).length;
    this.#announce([plural(STRINGS.suggestions, n), ...lines].join(". "));
  }

  // #line is a line of the list that is no suggestion: a source's sentence,
  // or that it is unavailable.
  #line(text) {
    return h("li", { class: "k-picker-notice", role: "presentation" }, text);
  }

  // #showNotice shows lines (sentences of the pickers, or that one is
  // unavailable) in the list's place, and says them.
  #showNotice(lines) {
    this.#list.replaceChildren(...lines.map((l) => this.#line(l)));
    this.#pop.hidden = false;
    this.#align();
    this.#announce(lines.join(". "));
  }

  #row(it, i, q) {
    const opens = typeof it.search === "string" && it.search !== "";
    const why = typeof it.disabled === "string" && !opens ? it.disabled : "";
    const ic = opens ? "folder" : kindIcon(it.group);
    const problems = Number.isInteger(it.problems) && it.problems > 0 ? it.problems : 0;
    return h("li", { id: `${this.#id}-${i}`, role: "option", "aria-selected": "false", "aria-disabled": why ? "true" : null, class: why ? "k-picker-disabled" : null, "data-i": i },
      ic ? icon(ic) : null,
      h("span", { class: "k-picker-main" },
        h("span", { class: "k-picker-label", title: it.label }, ...marked(it.label, q)),
        it.limited === true ? h("span", { class: "k-badge", title: STRINGS.limitedWhy }, STRINGS.limited) : null,
        typeof it.description === "string" && it.description ? h("span", { class: "k-picker-ref", title: it.description }, ...marked(it.description, q)) : null,
        why ? h("span", { class: "k-picker-why" }, fill(STRINGS.cannotPick, { why })) : null),
      ...(Array.isArray(it.badges) ? it.badges : []).filter((b) => typeof b?.label === "string" && b.label).slice(0, 5)
        .map((b) => h("span", { class: `k-badge ${TONES[b.tone] ?? ""}`.trim() }, b.label)),
      problems ? h("span", { class: "k-badge k-tone-danger" }, plural(STRINGS.problems, problems)) : null);
  }

  // #align keeps the list, which may be wider than the box, on the screen:
  // under the box from its left edge, or from its right edge when that would
  // run past the window.
  #align() {
    this.#pop.classList.remove("k-picker-pop-end");
    if (this.#pop.getBoundingClientRect().right > document.documentElement.clientWidth - 4) {
      this.#pop.classList.add("k-picker-pop-end");
    }
  }

  #moreRow(i) {
    return h("li", { id: `${this.#id}-${i}`, role: "option", "aria-selected": "false", class: "k-picker-more", "data-i": i }, STRINGS.loadMore);
  }

  #close() {
    this.#rows = [];
    this.#active = -1;
    if (!this.#pop) return;
    this.#pop.hidden = true;
    this.#preview.hidden = true;
    this.#list.replaceChildren();
    this.#box.setAttribute("aria-expanded", "false");
    this.#box.removeAttribute("aria-activedescendant");
    this.#box.removeAttribute("aria-describedby");
  }

  get #open() {
    return !!this.#pop && !this.#pop.hidden && this.#rows.length > 0;
  }

  // #reveal scrolls li into the list's view and, for the first row of a
  // group, its heading too, so the keyboard never leaves it hidden.
  #reveal(li) {
    const group = li.closest(".k-picker-group");
    const title = group?.querySelector(".k-picker-group-title");
    if (title && group.querySelector("li[data-i]") === li) title.scrollIntoView({ block: "nearest" });
    li.scrollIntoView({ block: "nearest" });
  }

  // #mark makes row i the active one: marked, announced to assistive
  // technology through the box, and previewed. -1 marks none.
  #mark(i, scroll = true) {
    this.#active = i;
    for (const li of this.#list.querySelectorAll("li[data-i]")) {
      const on = Number(li.dataset.i) === i;
      li.setAttribute("aria-selected", String(on));
      if (on && scroll) this.#reveal(li);
    }
    if (i >= 0) this.#box.setAttribute("aria-activedescendant", `${this.#id}-${i}`);
    else this.#box.removeAttribute("aria-activedescendant");
    this.#showPreview(this.#rows[i]);
  }

  // #showPreview shows the active row's preview card (previewCard).
  #showPreview(it) {
    const parts = it && !it.more ? previewCard(it) : [];
    if (!parts.length) {
      this.#preview.hidden = true;
      this.#box.removeAttribute("aria-describedby");
      return;
    }
    this.#preview.replaceChildren(...parts);
    this.#preview.hidden = false;
    this.#box.setAttribute("aria-describedby", this.#preview.id);
  }

  #move(to) {
    const n = this.#rows.length;
    if (n) this.#mark((to + n) % n);
  }

  #announce(text) {
    if (this.#status) this.#status.textContent = text;
  }

  // ---- picking ----

  // #pick takes row i, or loads more for the load more row.
  #pick(i) {
    const it = this.#rows[i];
    if (!it) return;
    if (it.more) {
      this.#loadMore();
      return;
    }
    // A group, such as a folder: look in it, as if its name were typed.
    if (typeof it.search === "string" && it.search) {
      this.#box.value = it.search;
      this.#box.focus();
      this.#box.dispatchEvent(new Event("input", { bubbles: true }));
      return;
    }
    if (typeof it.disabled === "string") {
      this.#announce(fill(STRINGS.cannotPick, { why: it.disabled }));
      return;
    }
    const from = this.#from.get(it);
    if (from !== undefined) this.#origin.set(it.value, from);
    const detail = { value: it.value, label: it.label };
    if (typeof it.description === "string") detail.description = it.description;
    if (this.#multiple) {
      const typed = this.#text() !== "";
      if (!this.#add(it.value, infoOf(it))) return;
      this.#box.value = "";
      this.#announce(fill(STRINGS.added, { label: it.label }));
      // The focus never left: keep offering the rest, without the one just
      // picked, then refresh for what is now typed (nothing), rather than
      // closing and opening again.
      if (this.#full()) this.#close();
      else {
        this.#render();
        if (typed) this.#search("");
      }
    } else {
      this.#close();
      this.#info.set(it.value, infoOf(it));
      this.#input.value = it.value;
      this.#fire(true);
    }
    this.#remember(it.value);
    this.dispatchEvent(new CustomEvent("kigumi:pick", { bubbles: true, detail }));
  }

  #loadMore() {
    const { answers, q } = this.#offered;
    if (answers.some((a) => a?.next)) this.#search(q, true);
  }

  // #custom takes what is typed as it is: the server checks every value.
  #custom() {
    const parts = parseValues(this.#box.value);
    if (!parts.length) return false;
    for (const v of parts) this.#add(v);
    this.#box.value = "";
    if (this.#open) this.#render();
    return true;
  }

  // ---- events ----

  #onFocus = () => {
    this.#focused = true;
    this.#showLabel();
    if (!this.#locked) this.#search(this.#focusText());
  };

  // #focusText is what to search for when the box gets the focus: what the
  // user typed, but not a value picked or set, which would find only itself.
  #focusText() {
    return this.#multiple || this.#typed ? this.#text() : "";
  }

  // Clicked again while it has the focus, such as after Escape.
  #onBoxClick = () => {
    if (!this.#open && !this.#locked) this.#search(this.#focusText());
  };

  #onInput = (e) => {
    if (e.detail?.kigumiPick || this.#locked) return;
    if (!this.#multiple) this.#typed = true;
    clearTimeout(this.#timer);
    const q = this.#text();
    this.#timer = setTimeout(() => this.#search(q), PICKER_DELAY);
  };

  #onKey = (e) => {
    const open = this.#open;
    const empty = this.#box.value === "";
    switch (e.key) {
      case "ArrowDown":
        e.preventDefault();
        if (open) this.#move(this.#active + 1);
        else if (!this.#locked) this.#search(this.#text());
        return;
      case "ArrowUp":
        if (!open) return;
        e.preventDefault();
        this.#move(this.#active <= 0 ? this.#rows.length - 1 : this.#active - 1);
        return;
      case "Escape":
        if (!open && (!this.#pop || this.#pop.hidden)) return;
        e.preventDefault();
        e.stopPropagation(); // not also the dialog the picker is in
        this.#close();
        return;
      case "Enter":
      case ",":
        if (e.key === "," && !(this.#multiple && this.hasAttribute("allow-custom"))) return;
        // A key the picker uses is its own: neither the form nor a page's
        // handler (such as one going to the next step) sees it.
        if (open && this.#active >= 0 && e.key === "Enter") {
          e.preventDefault(); // pick, without submitting the form
          e.stopPropagation();
          this.#pick(this.#active);
        } else if (this.#multiple && this.#text()) {
          e.preventDefault(); // never a half-typed value sent with the form
          e.stopPropagation();
          if (this.hasAttribute("allow-custom")) this.#custom();
        }
        return;
      case "Backspace":
        if (this.#multiple && empty && this.#values.length && !this.#locked) {
          e.preventDefault();
          this.#remove(this.#values.at(-1));
        }
        return;
      case "ArrowLeft":
        if (this.#multiple && empty && this.#chips.lastElementChild) {
          e.preventDefault();
          this.#close();
          this.#chips.lastElementChild.focus();
        }
    }
  };

  #onClick = (e) => {
    const li = e.target.closest("li[data-i]");
    if (li) this.#pick(Number(li.dataset.i));
  };

  #onHover = (e) => {
    const li = e.target.closest("li[data-i]");
    if (li && Number(li.dataset.i) !== this.#active) this.#mark(Number(li.dataset.i), false);
  };

  #onBlur = () => {
    this.#focused = false;
    this.#showLabel();
    clearTimeout(this.#timer);
    this.#abort?.abort();
    this.#close();
    // A typed value is kept as it is when custom ones are taken.
    if (this.#multiple && this.hasAttribute("allow-custom") && this.#text()) this.#custom();
  };

  // The chips: left and right move between them, Delete (or Backspace)
  // removes the focused one and the focus goes to its neighbour.
  #onChipKey = (e) => {
    const chip = e.target.closest(".k-picker-chip");
    if (!chip) return;
    const chips = [...this.#chips.children];
    const i = chips.indexOf(chip);
    if (e.key === "ArrowLeft" && i > 0) chips[i - 1].focus();
    else if (e.key === "ArrowRight") (chips[i + 1] ?? this.#box).focus();
    else if ((e.key === "Delete" || e.key === "Backspace") && !this.#locked) {
      this.#remove(chip.dataset.value);
      const rest = [...this.#chips.children];
      (rest[i] ?? rest[i - 1] ?? this.#box).focus();
    } else return;
    e.preventDefault();
  };

  #onChipClick = (e) => {
    const btn = e.target.closest(".k-picker-chip-remove");
    if (!btn || this.#locked) return;
    this.#remove(btn.closest(".k-picker-chip").dataset.value);
    this.#box.focus();
  };
}

// ---- the preview card ----

// previewCard is the card of facts about a suggestion, the nodes to put in
// it: its label, why it cannot be picked, its badges and detail, and a link
// to open it. One card, wherever a suggestion or an entity ref is previewed:
// the picker's marked row and <kigumi-entity-ref>. It is none ([]) when the
// suggestion has nothing beyond its label to show, unless full, which shows
// the label and its second line too. open: false leaves the link out, for a
// ref that is a link already.
export function previewCard(it, { open = true, full = false } = {}) {
  const detail = Array.isArray(it?.detail) ? it.detail.filter((d) => typeof d?.label === "string" && typeof d.value === "string") : [];
  const badges = (Array.isArray(it?.badges) ? it.badges : []).filter((b) => typeof b?.label === "string" && b.label).slice(0, 5);
  const href = open ? safeHref(it?.href) : "";
  const why = typeof it?.disabled === "string" && !it.search ? it.disabled : "";
  const limited = it?.limited === true;
  const second = full && typeof it?.description === "string" ? it.description : "";
  if (typeof it?.label !== "string" || (!detail.length && !href && !why && !limited && !(full && (badges.length || second)))) return [];
  return [
    h("strong", { class: "k-picker-preview-title" }, it.label),
    second ? h("span", { class: "k-picker-ref" }, second) : null,
    full && badges.length ? h("span", { class: "k-picker-preview-badges" }, ...badges.map((b) => h("span", { class: `k-badge ${TONES[b.tone] ?? ""}`.trim() }, b.label))) : null,
    why ? h("p", { class: "k-picker-why" }, fill(STRINGS.cannotPick, { why })) : null,
    limited ? h("p", { class: "k-picker-why" }, STRINGS.limitedWhy) : null,
    detail.length ? h("dl", {}, ...detail.slice(0, 8).flatMap((d) => [h("dt", {}, d.label), h("dd", {}, d.value)])) : null,
    href ? h("a", { href, target: "_blank", rel: "noopener noreferrer", tabindex: -1 }, STRINGS.open) : null,
  ].filter(Boolean);
}

// ---- <kigumi-entity-ref> ----

// <kigumi-entity-ref> previews the entity it names in the preview card
// (previewCard), from what the catalog's entity picker answers the user
// (lookup): hovered, or when the focus is in it, such as on the link it
// wraps; Escape, or the pointer or focus leaving, hides it. Its content is
// the page's, shown as it is: an entity the user may not read, one that
// is gone, or no answer shows no card and no error. Answers are kept for
// the page, one lookup per ref.
//
//   <kigumi-entity-ref ref="component:default/payments"><a href="/catalog/component/default/payments">payments</a></kigumi-entity-ref>
//
// source names another picker of entities, <plugin>/<id>, than the
// catalog's (catalog/entity), such as a catalog plugin of another name.
export const ENTITY_REF_ATTRS = ["ref", "source"];
const DEFAULT_ENTITY_SOURCE = "catalog/entity";
// An entity ref in full: kind:namespace/name, which never holds a comma.
const ENTITY_REF_RE = /^[a-z0-9][a-z0-9.-]*:[a-z0-9][a-z0-9._-]*\/[^\s/,]+$/i;
const HOVER_DELAY = 300;
const LEAVE_DELAY = 150;
const previews = new Map(); // source + "\n" + ref -> promise of the suggestion, or null

// entityPreview is what the picker source says of ref, a suggestion, or
// null for a missing one or no answer; asked once per page.
export function entityPreview(source, ref) {
  const m = SOURCE_RE.exec(source);
  if (!m || !ENTITY_REF_RE.test(ref)) return Promise.resolve(null);
  const key = `${source}\n${ref}`;
  if (!previews.has(key)) {
    previews.set(key, Promise.resolve()
      .then(() => transport.get(`/api/_cap/picker.v1@${m[1]}/pickers/${m[2]}/values?${new URLSearchParams({ value: ref })}`))
      .then((res) => (res.ok ? res.json() : null))
      .then((body) => {
        const it = Array.isArray(body?.items) ? body.items[0] : null;
        return validItem(it) && it.value === ref && !it.missing ? it : null;
      })
      .catch(() => null));
  }
  return previews.get(key);
}

let entityRefIDs = 0;

class KigumiEntityRef extends (globalThis.HTMLElement ?? class {}) {
  #card = null;
  #timer = 0;
  #seq = 0;
  #by = null; // the element the card describes while shown for the focus

  connectedCallback() {
    this.addEventListener("pointerenter", this.#onEnter);
    this.addEventListener("pointerleave", this.#onLeave);
    this.addEventListener("focusin", this.#onFocus);
    this.addEventListener("focusout", this.#onBlur);
  }

  disconnectedCallback() {
    this.#hide();
  }

  #onEnter = () => {
    clearTimeout(this.#timer);
    if (!this.#shown) this.#timer = setTimeout(() => this.#show(null), HOVER_DELAY);
  };

  #onLeave = () => {
    clearTimeout(this.#timer);
    if (!this.contains(document.activeElement)) this.#timer = setTimeout(() => this.#hide(), LEAVE_DELAY);
  };

  #onFocus = (e) => {
    clearTimeout(this.#timer);
    this.#show(e.target);
  };

  #onBlur = (e) => {
    if (!this.contains(e.relatedTarget)) this.#hide();
  };

  // Escape hides the card wherever the focus is, as WCAG's content on hover
  // or focus asks, and is the page's otherwise.
  #onKey = (e) => {
    if (e.key !== "Escape" || !this.#shown) return;
    e.stopPropagation();
    this.#hide();
  };

  get #shown() {
    return !!this.#card && !this.#card.hidden;
  }

  async #show(by) {
    const seq = ++this.#seq;
    const ref = this.getAttribute("ref") ?? "";
    const it = await entityPreview(this.getAttribute("source") || DEFAULT_ENTITY_SOURCE, ref);
    if (seq !== this.#seq || !this.isConnected) return;
    const parts = it ? previewCard(it, { open: !this.querySelector("a[href]"), full: true }) : [];
    if (!parts.length) return;
    this.#card ??= h("div", { id: `kigumi-entity-ref-${++entityRefIDs}`, class: "k-picker-preview k-entity-card", role: "tooltip", popover: "manual", hidden: true });
    this.#card.replaceChildren(...parts);
    if (!this.#card.isConnected) this.append(this.#card);
    this.#card.hidden = false;
    this.#card.showPopover?.();
    this.#place();
    document.addEventListener("keydown", this.#onKey, true);
    this.#by = by;
    by?.setAttribute("aria-describedby", this.#card.id);
  }

  // #place puts the card under the ref, or above it when there is no room
  // below, and inside the window.
  #place() {
    const r = this.getBoundingClientRect();
    const c = this.#card.getBoundingClientRect();
    const top = r.bottom + 4 + c.height > innerHeight && r.top - 4 - c.height > 0 ? r.top - 4 - c.height : r.bottom + 4;
    this.#card.style.left = `${Math.max(4, Math.min(r.left, innerWidth - c.width - 4))}px`;
    this.#card.style.top = `${top}px`;
  }

  #hide() {
    clearTimeout(this.#timer);
    this.#seq++;
    document.removeEventListener("keydown", this.#onKey, true);
    if (this.#by?.getAttribute("aria-describedby") === this.#card?.id) this.#by.removeAttribute("aria-describedby");
    this.#by = null;
    if (!this.#shown) return;
    this.#card.hidePopover?.();
    this.#card.hidden = true;
  }
}

if (globalThis.customElements && !customElements.get("kigumi-entity-ref")) customElements.define("kigumi-entity-ref", KigumiEntityRef);

// infoOf is what the picker remembers of a suggestion.
function infoOf(it) {
  const info = { label: it.label };
  if (typeof it.description === "string") info.description = it.description;
  // A value the provider says cannot be picked, such as a kept one the user
  // may no longer use, is drawn as such rather than as an ordinary choice.
  if (typeof it.disabled === "string" && it.disabled) info.disabled = it.disabled;
  // One the user may only find is said to be limited wherever it shows.
  if (it.limited === true) info.limited = true;
  return info;
}

if (globalThis.customElements && !customElements.get("kigumi-picker")) customElements.define("kigumi-picker", KigumiPicker);
