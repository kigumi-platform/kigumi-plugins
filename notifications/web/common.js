// What the plugin's pages share: building elements, calling the API, times
// and the tabs between the pages.
await customElements.whenDefined("kigumi-shell");
export const shell = document.querySelector("kigumi-shell");
export const $ = (id) => document.getElementById(id);
// The pages are under the mount the scripts were loaded from; the API is
// under /api and the same mount.
export const PREFIX = new URL(".", import.meta.url).pathname.replace(/\/assets\/$/, "");
const API = "/api" + PREFIX;

export function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v === true ? "" : v);
  }
  n.append(...kids.flat().filter((k) => k != null));
  return n;
}

// api calls path under the plugin's API, such as "/silences".
export async function api(path, init = {}) {
  const r = await fetch(API + path, { ...init, headers: { Accept: "application/json", ...(init.body ? { "Content-Type": "application/json" } : {}) } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) {
    const err = new Error(body?.error?.message ?? `HTTP ${r.status}`);
    err.status = r.status;
    throw err;
  }
  return body;
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
export const dtf = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

export function relative(d) {
  const s = (d.getTime() - Date.now()) / 1000;
  if (s > 0 && s < 120) return rtf.format(Math.max(1, Math.round(s)), "second"); // soon, such as a next try
  if (Math.abs(s) < 120) return "Just now";
  const units = [["year", 31536000], ["month", 2592000], ["day", 86400], ["hour", 3600], ["minute", 60]];
  const [unit, size] = units.find(([, n]) => Math.abs(s) >= n) || ["minute", 60];
  return rtf.format(Math.round(s / size), unit);
}

// time is a <time> saying when, relative, with the date on hover.
export function time(at) {
  const d = new Date(at);
  return el("time", { datetime: d.toISOString(), title: dtf.format(d) }, relative(d));
}

export const refName = (ref) => ref.replace(/^[a-z]+:default\//, "").replace(/^[a-z]+:/, "");

// isManager is whether the viewer may see the delivery record, and so make
// global silences and change any group: asked once per page.
let manager;
export function isManager() {
  manager ??= api("/deliveries?limit=1").then(() => true, () => false);
  return manager;
}

// tabs draws the links between the pages into #tabs, current marked.
export async function tabs(current) {
  const pages = [["", "Inbox"], ["settings/", "Settings"], ["silences/", "Silences"]];
  if (await isManager()) pages.push(["deliveries/", "Deliveries"]);
  $("tabs").replaceChildren(...pages.map(([path, label]) =>
    el("a", { href: `${PREFIX}/${path}`, "aria-current": path === current ? "page" : null }, label)));
}
