// The inbox page: the user's notifications, newest first, to open, mark
// read and dismiss.
await customElements.whenDefined("kigumi-shell");
const shell = document.querySelector("kigumi-shell");
const $ = (id) => document.getElementById(id);
// The API is under /api and the mount the page was loaded from.
const PREFIX = new URL(".", import.meta.url).pathname.replace(/\/assets\/$/, "");
const API = "/api" + PREFIX + "/notifications";

function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null) continue;
    if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v);
  }
  n.append(...kids.filter((k) => k != null));
  return n;
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
const dtf = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

function relative(d) {
  const s = (d.getTime() - Date.now()) / 1000;
  if (Math.abs(s) < 120) return "Just now";
  const units = [["year", 31536000], ["month", 2592000], ["day", 86400], ["hour", 3600], ["minute", 60]];
  const [unit, size] = units.find(([, n]) => Math.abs(s) >= n) || ["minute", 60];
  return rtf.format(Math.round(s / size), unit);
}

async function api(path, init = {}) {
  const r = await fetch(API + path, { ...init, headers: { Accept: "application/json", ...(init.body ? { "Content-Type": "application/json" } : {}) } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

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
const groupName = (ref) => ref.replace(/^group:default\//, "").replace(/^group:/, "");

function distinct(f) {
  const seen = new Map();
  for (const n of items) {
    const o = f(n);
    if (o && !seen.has(o[0])) seen.set(o[0], o[1]);
  }
  return [...seen].sort((a, b) => a[1].localeCompare(b[1]));
}

const params = new URLSearchParams(location.search);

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

function render() {
  drawFilters();
  const sel = chosen();
  const shown = items.filter((n) => matches(n, sel));
  const filtered = Object.keys(sel).length > 0 || $("search").q.value.trim() !== "";
  $("read-all").hidden = !items.some((n) => !n.read);
  $("clear").hidden = Object.keys(sel).length === 0;
  document.querySelector(".filters > summary").textContent = `Filters${Object.keys(sel).length ? ` (${Object.keys(sel).length})` : ""}`;
  $("empty").hidden = shown.length > 0;
  $("empty").textContent = filtered ? "No notifications match." : "No notifications.";
  $("list").replaceChildren(...shown.map(row));
  // The address keeps the filters, so a filtered inbox can be bookmarked.
  const q = new URLSearchParams(sel);
  if ($("search").q.value.trim()) q.set("q", $("search").q.value.trim());
  history.replaceState(null, "", q.size ? `?${q}` : location.pathname);
}

function row(n) {
  const at = new Date(n.at);
  const from = [n.topicTitle || n.topic, n.plugin, viaGroup(n) ? `to ${groupName(viaGroup(n))}` : null].filter(Boolean).join(" · ");
  const open = n.link ? el("button", { type: "button", class: "secondary", onclick: () => go(n) }, "Open") : null;
  const read = n.read ? null : el("button", { type: "button", class: "secondary", onclick: () => markRead([n.id]) }, "Mark read");
  const dismiss = el("button", { type: "button", class: "secondary", "aria-label": `Dismiss ${n.title}`, onclick: () => remove(n) }, "Dismiss");
  return el("article", { class: `k-card note ${n.read ? "read" : "unread"} ${n.severity}` },
    el("div", {},
      el("p", { class: "title" }, n.title),
      n.body ? el("p", { class: "body" }, n.body) : null,
      el("p", { class: "meta k-muted" }, el("time", { datetime: at.toISOString(), title: dtf.format(at) }, relative(at)), ` · ${from}`)),
    el("div", { class: "actions" }, open, read, dismiss));
}

async function load() {
  try {
    items = (await api("")).items;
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

$("read-all").addEventListener("click", () => markRead(null));
$("filter").addEventListener("change", render);
$("filter").addEventListener("submit", (e) => e.preventDefault());
$("search").addEventListener("submit", (e) => e.preventDefault());
$("search").q.value = params.get("q") ?? "";
$("search").q.addEventListener("input", render);
$("clear").addEventListener("click", (e) => {
  e.preventDefault();
  for (const f of FILTERS) $("filter")[f.name].value = "";
  render();
});
load();
