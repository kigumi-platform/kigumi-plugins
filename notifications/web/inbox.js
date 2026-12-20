// The inbox page: the user's notifications, newest first, to open, mark
// read and dismiss.
import { $, PREFIX, api as call, dtf, el, matchersOf, refName, relative, shell, tabs } from "./common.js";
import { timeZone } from "/_kigumi/ui/time.js";
import { pager, SIZES } from "/_kigumi/ui/pager.js";

const api = (path, init) => call("/notifications" + path, init);

let items = [];

// The shell's bell lists the same inbox: each tells the other when it
// changes it, naming itself so neither reloads for its own change.
const CHANGED = "kigumi:inbox-changed";
const changed = () => document.dispatchEvent(new CustomEvent(CHANGED, { detail: { source: "notifications" } }));
document.addEventListener(CHANGED, (e) => { if (e.detail?.source !== "notifications") load(); });

// The filters, in the sidebar's order: each a query parameter, its options
// drawn from the notifications with how many each has.
const SEVERITY = { info: "Info", warning: "Warning", danger: "Danger" };
const FILTERS = [
  { name: "status", options: () => [["unread", "Unread"], ["read", "Read"]], match: (n, v) => (v === "unread") !== n.read },
  { name: "severity", options: () => Object.entries(SEVERITY), match: (n, v) => n.severity === v },
  { name: "plugin", options: () => distinct((n) => [n.plugin, n.plugin]), match: (n, v) => n.plugin === v },
  { name: "topic", options: () => distinct((n) => [`${n.plugin}/${n.topic}`, n.topicTitle || n.topic]), match: (n, v) => `${n.plugin}/${n.topic}` === v },
  { name: "reason", options: () => [["direct", "To you"], ...distinct((n) => viaGroup(n) ? [viaGroup(n), `To ${groupName(viaGroup(n))}`] : null)],
    match: (n, v) => (v === "direct" ? !viaGroup(n) : viaGroup(n) === v) },
];

// viaGroup is the group a notification reached the user through, if it did.
const viaGroup = (n) => (n.reason?.type === "group" && n.reason.ref) || null;
const groupName = refName;

function distinct(f) {
  const seen = new Map();
  for (const n of items) {
    const o = f(n);
    if (o && !seen.has(o[0])) seen.set(o[0], o[1]);
  }
  return [...seen].sort((a, b) => a[1].localeCompare(b[1]));
}

const params = new URLSearchParams(location.search);

// The inbox comes whole (at most the plugin's maxPerUser), and is shown a
// page at a time; the page and its size live in the address with the
// filters.
const SIZE = 50;
let page = Math.max(1, Number.parseInt(params.get("page"), 10) || 1);
let size = SIZES.includes(Number(params.get("limit"))) ? Number(params.get("limit")) : SIZE;

function chosen() {
  const form = $("filter");
  return Object.fromEntries(FILTERS.map((f) => [f.name, form[f.name].value]).filter(([, v]) => v));
}

function matches(n, sel, skip) {
  for (const f of FILTERS) if (f.name !== skip && sel[f.name] && !f.match(n, sel[f.name])) return false;
  const q = $("search").q.value.trim().toLowerCase();
  return !q || `${n.title}\n${n.body ?? ""}`.toLowerCase().includes(q);
}

// drawFilters fills each select with its options and, as the catalog
// does, how many notifications each would show with the other filters.
function drawFilters() {
  const form = $("filter");
  // On the first draw the selects are empty: the address has the values.
  const values = Object.fromEntries(FILTERS.map((f) => [f.name, form[f.name].value || params.get(f.name) || ""]));
  const sel = Object.fromEntries(Object.entries(values).filter(([, v]) => v));
  for (const f of FILTERS) {
    const s = form[f.name];
    const value = values[f.name];
    const opts = f.options();
    if (value && !opts.some(([v]) => v === value)) opts.push([value, value]);
    // As the catalog's, an option that would show nothing is left out,
    // unless it is the one chosen.
    const counted = opts.map(([v, label]) => [v, label, items.filter((n) => matches(n, sel, f.name) && f.match(n, v)).length]);
    s.replaceChildren(el("option", { value: "" }, "All"), ...counted.filter(([v, , count]) => count > 0 || v === value)
      .map(([v, label, count]) => el("option", { value: v }, `${label} (${count})`)));
    s.value = value;
  }
  // The address is read once, when the page opens; the form keeps them after.
  for (const f of FILTERS) params.delete(f.name);
}

// render shows page p of the notifications the filters keep; the last
// there is when p is past them, such as after dismissing a page's last.
function render(p = page) {
  drawFilters();
  const sel = chosen();
  const shown = items.filter((n) => matches(n, sel));
  const pages = Math.max(1, Math.ceil(shown.length / size));
  page = Math.min(Math.max(1, p), pages);
  const start = (page - 1) * size;
  const filtered = Object.keys(sel).length > 0 || $("search").q.value.trim() !== "";
  $("read-all").hidden = !items.some((n) => !n.read);
  $("clear").hidden = Object.keys(sel).length === 0;
  document.querySelector(".filters > summary").textContent = `Filters${Object.keys(sel).length ? ` (${Object.keys(sel).length})` : ""}`;
  $("empty").hidden = shown.length > 0;
  $("empty").textContent = filtered ? "No notifications match." : "No notifications.";
  $("list").replaceChildren(...shown.slice(start, start + size).map(row));
  $("pager").replaceChildren(shown.length === 0 ? "" : pager({
    page, pages, start, count: Math.min(size, shown.length - start), total: shown.length, size,
    label: "Pages of notifications",
    on: {
      page: (n) => {
        render(n);
        $("list").scrollIntoView({ block: "start" });
      },
      size: (n) => {
        size = n;
        render(1);
      },
    },
  }));
  // The address keeps the filters and the page, so a filtered inbox can be
  // bookmarked.
  const q = new URLSearchParams(sel);
  if ($("search").q.value.trim()) q.set("q", $("search").q.value.trim());
  if (page > 1) q.set("page", String(page));
  if (size !== SIZE) q.set("limit", String(size));
  history.replaceState(null, "", q.size ? `?${q}` : location.pathname);
}

function row(n) {
  const at = new Date(n.at);
  const from = [n.topicTitle || n.topic, n.plugin, viaGroup(n) ? `to ${groupName(viaGroup(n))}` : null].filter(Boolean).join(" · ");
  const read = n.read ? null : el("button", { type: "button", class: "secondary", onclick: () => markRead([n.id]) }, "Mark read");
  // Silence ones like it: a matcher for each thing it has, so a silence
  // made unchanged is narrow (a more severe one, or one sent another way,
  // still comes); removing matchers widens it.
  const similar = new URLSearchParams(matchersOf(n).map((m) => [m.name, m.value]));
  const silence = el("button", { type: "button", class: "secondary", title: "Silence notifications like this",
    onclick: () => location.assign(`${PREFIX}/silences/?${similar}`) }, "Silence");
  const dismiss = el("button", { type: "button", class: "secondary", "aria-label": `Dismiss ${n.title}`, onclick: () => remove(n) }, "Dismiss");
  // The title opens what it is about, marking it read; a new tab or window
  // opens it without.
  const local = n.link?.startsWith("/") && !n.link.startsWith("//");
  const title = local ? el("a", { href: n.link, onclick: (e) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    go(n);
  } }, n.title) : n.title;
  const says = n.read ? (n.severity === "info" ? "" : SEVERITY[n.severity]) : `Unread · ${SEVERITY[n.severity] ?? n.severity}`;
  const dot = says ? el("span", { class: "dot", role: "img", title: says, "aria-label": says }) : el("span", { class: "dot", "aria-hidden": "true" });
  return el("article", { class: `k-card note ${n.read ? "read" : "unread"} ${n.severity}` },
    dot,
    el("div", {},
      el("p", { class: "title" }, title),
      n.body ? el("p", { class: "body" }, n.body) : null,
      el("p", { class: "k-meta" }, el("time", { datetime: at.toISOString(), title: dtf.format(at) }, relative(at)), ` · ${from}`)),
    el("div", { class: "actions k-small" }, read, silence, dismiss));
}

async function load() {
  try {
    items = (await api(`?timezone=${encodeURIComponent(timeZone)}`)).items;
    render();
  } catch (err) {
    shell.notify(`Notifications are unavailable (${err.message}).`, "error");
  }
}

async function markRead(ids) {
  try {
    await api("/read", { method: "POST", body: JSON.stringify(ids ? { ids } : { all: true }) });
    for (const n of items) if (!ids || ids.includes(n.id)) n.read = true;
    render();
    changed();
  } catch (err) {
    shell.notify(err.message, "error");
  }
}

async function remove(n) {
  try {
    await api(`/${encodeURIComponent(n.id)}`, { method: "DELETE" });
    items = items.filter((m) => m !== n);
    render();
    changed();
  } catch (err) {
    shell.notify(err.message, "error");
  }
}

// go opens what the notification is about, marking it read first. Links
// are paths on this site; the server takes no other.
async function go(n) {
  if (!n.read) await markRead([n.id]);
  if (n.link.startsWith("/") && !n.link.startsWith("//")) location.assign(n.link);
}

tabs("");
$("read-all").addEventListener("click", () => markRead(null));
$("filter").addEventListener("change", () => render(1));
$("filter").addEventListener("submit", (e) => e.preventDefault());
$("search").addEventListener("submit", (e) => e.preventDefault());
$("search").q.value = params.get("q") ?? "";
$("search").q.addEventListener("input", () => render(1));
$("clear").addEventListener("click", (e) => {
  e.preventDefault();
  for (const f of FILTERS) $("filter")[f.name].value = "";
  render(1);
});
load();
