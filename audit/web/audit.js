// The Audit page: core's audit trail as the store has it, filtered by what
// the query string says (the form submits to the page itself, so a search
// is a link to share), newest first, with each event's details, live
// updates on request, and exports for those who may.
import { el, table, row, details, when } from "./render.js";
import { pager, SIZES } from "/_kigumi/ui/pager.js";
import { holdsButton } from "./holds.js";
import { restrictionsButton } from "./restrictions.js";

const api = document.querySelector("script[data-api]").dataset.api;
const form = document.getElementById("audit-filters");
const list = document.getElementById("audit-list");
const message = document.getElementById("audit-message");
const live = document.getElementById("audit-live");
const dialog = document.getElementById("audit-dialog");
const LIVE_EVERY = 5000;
const MAX_OFFSET = 10000;
const LIVE_HINT = "Adds events to the top as they are stored, every 5 seconds, while ticked";
const FILTERS = ["since", "type", "activity", "outcome", "severity", "actor", "resource", "trace", "group", "plugin", "request", "entity", "instance", "owner", "correlation", "from", "to"];

const params = new URLSearchParams(location.search);
if (!params.has("since") && !params.has("from") && !params.has("to")) params.set("since", "24h");
const filters = new URLSearchParams();
for (const k of FILTERS) {
  const v = params.get(k);
  if (v) filters.set(k, v);
  const field = form.elements.namedItem(k);
  if (field && params.has(k)) field.value = params.get(k);
}
// Filters the form has no field for, as in a shared link, go with it.
for (const k of FILTERS) {
  if (filters.has(k) && !form.elements.namedItem(k)) form.append(el("input", null, { type: "hidden", name: k, value: filters.get(k) }));
}
// Leave out empty fields, so the address holds only the filters set.
form.addEventListener("submit", () => {
  for (const f of form.elements) if (f.name && f.value === "") f.disabled = true;
});

// The rows per page, from the address so a link keeps it.
let size = Number(params.get("limit"));
if (!SIZES.includes(size)) size = 100;
filters.set("limit", String(size));
if (size !== 100 && !form.elements.namedItem("limit")) form.append(el("input", null, { type: "hidden", name: "limit", value: String(size) }));

let last = 0;
let tbody = null;
let timer = 0;
let total = 0;
let capped = false;
let page = Math.max(1, Math.floor(Number(params.get("page"))) || 1);
let shown = 0;

async function get(path) {
  const r = await fetch(api + path, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

function open(item) {
  const body = document.getElementById("audit-dialog-body");
  body.replaceChildren(details(item, undefined, {
    get,
    open,
    href: (id) => `?${new URLSearchParams({ correlation: id, since: "" })}`,
  }));
  dialog.showModal();
}
document.getElementById("audit-dialog-close").addEventListener("click", () => dialog.close());
// Nothing is lost by closing the details, so a click beside them closes them.
dialog.addEventListener("click", (e) => {
  if (e.target === dialog) dialog.close();
});

// load shows page p of the events, with the pager above and below.
async function load(p = page) {
  const q = new URLSearchParams(filters);
  if (p > 1) q.set("offset", String((p - 1) * size));
  const answer = await get(`/events?${q}`);
  page = p;
  if (p === 1) last = answer.last;
  total = answer.total ?? 0;
  capped = !!answer.totalCapped;
  shown = answer.items.length;
  remember();
  list.replaceChildren();
  tbody = null;
  if (!answer.items.length) {
    message.textContent = p > 1 && total > 0 ? "No events on this page." : "No events match.";
    message.hidden = false;
    if (p > 1 && total > 0) list.append(pagerNow());
  } else {
    message.hidden = true;
    const t = table(answer.items, open);
    tbody = t.querySelector("tbody");
    list.append(pagerNow(), t, pagerNow());
  }
  // Live adds to the first page only.
  live.disabled = p > 1;
  live.parentElement.title = p > 1 ? "Live shows new events on page 1" : LIVE_HINT;
  if (p > 1) clearTimeout(timer);
  else poll();
}

// remember puts the page and its size in the address, so a link or a
// reload shows the same page.
function remember() {
  const url = new URL(location.href);
  if (page > 1) url.searchParams.set("page", String(page));
  else url.searchParams.delete("page");
  if (size !== 100) url.searchParams.set("limit", String(size));
  else url.searchParams.delete("limit");
  history.replaceState(null, "", url);
}

// go moves to page p, from a pager, and brings the list's top into view.
function go(p) {
  // The margin keeps the top pager clear of the shell's sticky top bar.
  list.style.scrollMarginTop = "5rem";
  load(p).then(() => list.scrollIntoView({ block: "start" }), fail);
}

function pagerNow() {
  return pager({
    page, pages: Math.max(1, Math.ceil(total / size)), more: capped,
    // The store skips at most MAX_OFFSET; past that, narrow the filters.
    hasNext: page * size < total || (capped && page * size <= MAX_OFFSET),
    start: (page - 1) * size, count: tbody ? tbody.rows.length : shown, total, capped, size,
    label: "Pages of events",
    on: {
      page: go,
      size: (n) => {
        size = n;
        filters.set("limit", String(n));
        go(1);
      },
    },
  });
}

// redrawPagers updates the pagers' counts after Live added rows.
function redrawPagers() {
  for (const p of list.querySelectorAll(".k-pager")) p.replaceWith(pagerNow());
}

// poll adds what was stored since, on top, while Live is on.
async function poll() {
  clearTimeout(timer);
  if (!live.checked || page > 1) return;
  try {
    const q = new URLSearchParams(filters);
    q.set("after", String(last));
    const page = await get(`/events?${q}`);
    last = page.last;
    if (page.items.length) {
      if (!tbody) {
        await load(1);
      } else {
        for (const it of page.items) tbody.prepend(row(it, open));
        total += page.items.length;
        redrawPagers();
      }
    }
  } catch (err) {
    console.warn("audit: cannot refresh:", err);
  }
  timer = setTimeout(poll, LIVE_EVERY);
}
live.addEventListener("change", poll);

function fail(err) {
  message.hidden = false;
  message.className = "k-error";
  message.textContent = `The audit trail cannot be shown (${err.message}).`;
}

async function access() {
  const a = await get("/access");
  const scope = document.getElementById("audit-scope");
  if (!a.readAll) {
    scope.replaceChildren(el("p", "You see what you did yourself. Those with audit.event.read see everyone's.", { class: "k-banner k-tone-info" }));
  }
  // Everyone may export what they did; those who may, everything.
  exportMenu(a.export);
  holdsButton(document.getElementById("audit-actions"));
  if (a.restrict) restrictionsButton(document.getElementById("audit-actions"));
  if (a.readAll) status().catch((err) => console.warn("audit: no status:", err));
}

function exportMenu(all) {
  const menu = el("details", null, { class: "k-menu secondary" });
  menu.append(el("summary", "Export"));
  const items = el("div", null, { class: "audit-export" });
  items.append(el("p", all ? "The events the filters pick" : "What you did yourself, as the filters pick", { class: "k-meta" }));
  // Each a format, with what it is for: the same words in each.
  const item = (tag, label, hint, attrs) => {
    const e = el(tag, null, attrs);
    e.append(el("strong", label), el("span", hint));
    return e;
  };
  const q = new URLSearchParams(filters);
  if (!all) q.set("mine", "true");
  for (const [label, hint, format] of [
    ["JSON Lines", "Every field of each event", "jsonl"],
    ["OCSF", "For SIEMs and data lakes that take OCSF", "ocsf"],
    ["CSV", "One row an event, for spreadsheets", "csv"],
  ]) {
    q.set("format", format);
    items.append(item("a", label, hint, { href: `${api}/export?${q}`, download: "" }));
  }
  if (all) {
    const bundle = item("button", "Signed bundle", "For auditors, to verify nothing was changed", { type: "button" });
    bundle.addEventListener("click", () => {
      menu.open = false;
      document.getElementById("audit-bundle").showModal();
    });
    items.append(bundle);
  }
  menu.append(items);
  document.getElementById("audit-actions").append(menu);
}

const bundleDialog = document.getElementById("audit-bundle");
document.getElementById("audit-bundle-cancel").addEventListener("click", () => bundleDialog.close());
bundleDialog.querySelector("form").addEventListener("submit", (ev) => {
  const f = ev.target.elements;
  // The days as the user's own: from local midnight to local midnight.
  const day = (v) => new Date(`${v}T00:00:00`).toISOString();
  const q = new URLSearchParams({ from: day(f.from.value), to: day(f.to.value) });
  const a = el("a", null, { href: `${api}/bundle?${q}`, download: "" });
  document.body.append(a);
  a.click();
  a.remove();
});

async function status() {
  const st = await get("/status");
  const box = document.getElementById("audit-status");
  // Each core instance writes a chain of its own; name it only when there
  // are several.
  const several = st.instances.length > 1;
  for (const i of st.instances) {
    const p = el("p", null, { class: "k-meta" });
    if (several) p.append(`${i.instance}: `);
    p.append(`${i.events} events kept`);
    if (i.oldest) p.append(`, since ${when(i.oldest)}`);
    p.append(i.signedThrough >= i.last
      ? ". All are signed."
      : `. Signed up to event ${i.signedThrough}; newer ones are signed at core's next checkpoint. `);
    if (i.problems > 0) {
      p.append(el("span", `${i.problems} broken in the chain`, { class: "k-badge k-tone-danger" }));
      p.append(" The events marked broken say why.");
    }
    box.append(p);
  }
  const kept = st.retentionRules.length
    ? `Kept here for ${st.retentionDays} days, or as long as the ${st.retentionRules.length === 1 ? "retention rule says" : `${st.retentionRules.length} retention rules say`} for the events it matches`
    : `Kept here for ${st.retentionDays} days`;
  const holds = st.holds ? `; ${st.holds} legal ${st.holds === 1 ? "hold keeps" : "holds keep"} what ${st.holds === 1 ? "it covers" : "they cover"} longer` : "";
  box.append(el("p", `${kept}${holds}. Older events are in core's audit log, and in any other audit sinks set up.`, { class: "k-meta" }));
}

access()
  .then(() => load())
  .catch(fail);
