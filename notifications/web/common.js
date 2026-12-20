// What the plugin's pages share: building elements, calling the API, times
// and the tabs between the pages.
import { formatter } from "/_kigumi/ui/time.js";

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
export const dtf = formatter({ dateStyle: "medium", timeStyle: "short" });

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

// MATCHERS are the fields a silence matches, as the server's matcherNames
// (TestSilenceFields checks), besides label.<key>: each with its label and
// how a notification in the inbox gives its value, or null where it gives
// none worth silencing on.
export const MATCHERS = {
  plugin: ["Plugin", (n) => n.plugin],
  topic: ["Topic", (n) => n.topic],
  severity: ["Severity", (n) => n.severity],
  channel: ["Channel", null], // an inbox item is the inbox copy: "inbox" would leave its email
  recipient: ["Recipient", null], // the viewer, whom their own silence covers anyway
  group: ["Through group", (n) => (n.reason?.type === "group" && n.reason.ref) || null],
};

// matchersOf answers a matcher for each thing n has, every field above and
// each label, for a silence of notifications like it.
export function matchersOf(n) {
  const out = Object.entries(MATCHERS).flatMap(([name, [, of]]) => {
    const value = of?.(n);
    return value ? [{ name, op: "=", value }] : [];
  });
  for (const [k, v] of Object.entries(n.labels ?? {})) out.push({ name: `label.${k}`, op: "=", value: v });
  return out;
}

// catalogHref is the catalog's page of the entity ref names.
export const catalogHref = (ref) => {
  const [kind, rest] = ref.split(":");
  return `/catalog/${kind}/${rest}`;
};

export const refName = (ref) => ref.replace(/^[a-z.]+:default\//, "").replace(/^[a-z.]+:/, "");

// ADMIN is whether this is an administrator's page, under /admin/: the
// same page with everyone's, not only the viewer's.
export const ADMIN = new URL(location.href).pathname.startsWith(`${PREFIX}/admin/`);

// access is what the viewer may do with everyone's, by area:
// {deliveries, silences}, each {read, manage}; asked once per page.
const NONE = { read: false, manage: false };
let granted;
export function access() {
  granted ??= api("/preferences").then((p) => p.access, () => ({ deliveries: NONE, silences: NONE }));
  return granted;
}

// tabs draws the links between the pages into #tabs, current marked: the
// viewer's own pages, or on an administrator's page those they may see.
export async function tabs(current) {
  let pages = [["", "Inbox"], ["preferences/", "Preferences"], ["silences/", "Silences"], ["deliveries/", "Deliveries"]];
  if (ADMIN) {
    const a = await access();
    pages = [a.deliveries.read && ["admin/deliveries/", "Deliveries"], (a.deliveries.read || a.silences.read) && ["admin/groups/", "Group routing"], a.silences.read && ["admin/silences/", "Silences"]].filter(Boolean);
    // The menu opens Deliveries: without it, the first page they may see.
    if (!pages.some(([path]) => path === current) && pages.length) location.replace(`${PREFIX}/${pages[0][0]}`);
    document.querySelector(".k-title h1").textContent = "Notification administration";
    document.title = `${document.title} · administration`;
    $("tabs").after(el("p", { class: "k-muted" }, "Showing everyone's, not only yours. ", el("a", { href: `${PREFIX}/` }, "Your own notifications")));
  }
  $("tabs").replaceChildren(...pages.map(([path, label]) =>
    el("a", { href: `${PREFIX}/${path}`, "aria-current": path === current ? "page" : null }, label)));
}
