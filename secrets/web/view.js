// What the tabs and the Secrets page share: plain markup with kit classes.

import { format } from "/_kigumi/ui/time.js";

export function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null) e.setAttribute(k, v);
  e.append(...children.filter((c) => c != null));
  return e;
}

export function icon(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("width", "16");
  svg.setAttribute("height", "16");
  const use = document.createElementNS(ns, "use");
  use.setAttribute("href", `/_kigumi/ui/icons.svg#i-${name}`);
  svg.append(use);
  return svg;
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

export function when(s) {
  const d = s ? new Date(s) : null;
  if (!d || Number.isNaN(d.getTime())) return el("span", { class: "k-muted" }, "—");
  const secs = Math.round((d.getTime() - Date.now()) / 1000);
  let text = relative.format(secs, "second");
  for (const [unit, size] of [["year", 31536000], ["month", 2592000], ["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (Math.abs(secs) >= size) {
      text = relative.format(Math.round(secs / size), unit);
      break;
    }
  }
  return el("time", { datetime: d.toISOString(), title: format(d) }, text);
}

const badge = (text, tone) => el("span", { class: `k-badge ${tone ? `k-tone-${tone}` : ""}`.trim() }, text);

const STORE = { ready: ["Ready", "ok"], notReady: ["Not ready", "danger"], unavailable: ["Unavailable", "warning"] };

export function storeState(st) {
  const [text, tone] = STORE[st.state] ?? [st.state, ""];
  return badge(text, tone);
}

const STATE = {
  found: ["Found", "ok"],
  missing: ["Missing", "danger"],
  deleted: ["Deleted", "danger"],
  propertyMissing: ["Property missing", "danger"],
  notAllowed: ["No access", "warning"],
  notUsable: ["Can't be used", "danger"],
  unavailable: ["Unavailable", "warning"],
};
const WARNING = { expiring: ["Expires soon", "warning"], expired: ["Expired", "danger"], rotationOverdue: ["Rotation overdue", "warning"] };

// secretState is how a secret is, and what to do about it.
export function secretState(s) {
  const [text, tone] = WARNING[s.warning] ?? STATE[s.state] ?? [s.state, ""];
  const td = el("td", null, badge(text, tone));
  if (s.message) td.append(el("div", { class: "k-muted k-small" }, s.message));
  const due = s.expiresAt ? ["Expires ", s.expiresAt] : s.rotateBy ? ["Change by ", s.rotateBy] : null;
  if (due && s.state === "found") td.append(el("div", { class: "k-muted k-small" }, due[0], when(due[1])));
  if (s.stale) td.append(el("div", { class: "k-muted k-small" }, "The store is unavailable. Last checked ", when(s.checkedAt)));
  return td;
}

// properties are the names of the values in a secret.
export function properties(s) {
  if (!s.properties?.length) return null;
  const line = el("span", null, s.properties.length === 1 ? "Property: " : "Properties: ");
  s.properties.forEach((p, i) => line.append(i ? ", " : "", el("code", null, p)));
  return line;
}

// refName is an entity's name as people read it.
export const refName = (ref) => ref.slice(ref.indexOf("/") + 1);

export function thead(...names) {
  const tr = el("tr");
  for (const n of names) tr.append(n ? el("th", { scope: "col" }, n) : el("th", { class: "k-actions" }, el("span", { class: "k-sr" }, "Actions")));
  return el("thead", null, tr);
}

const copyItem = (label, text, hint) => el("button", { type: "button", "data-k-copy-text": text, title: hint }, icon("copy"), label);

// menu is what a person can do with a secret: go to it in the backend, or
// copy where it is. Their own access to the backend decides what they get.
export function menu(s, st) {
  const backend = st?.backend || "the store";
  const parts = [...(st?.location ?? []), ...s.key.split("/")];
  const ref = `{store: ${st ? storeName(st.store) : ""}, key: ${JSON.stringify(s.key)}${s.property ? `, property: ${JSON.stringify(s.property)}` : ""}}`;
  const items = el("div");
  if (s.url) items.append(el("a", { href: s.url, target: "_blank", rel: "noopener noreferrer" }, icon("external"), `Open in ${backend}`));
  if (s.readCommand) {
    items.append(copyItem("Copy read command", [st?.signInCommand, s.readCommand].filter(Boolean).join("\n"), `Run it in a terminal. You need your own access to ${backend}.`));
  }
  if (st?.location) items.append(copyItem("Copy path", parts.join("/")));
  if (st) items.append(copyItem("Copy reference", ref, "To name this secret in an entity"));
  if (!items.childElementCount) return el("td", { class: "k-actions" });
  return el("td", { class: "k-actions" },
    el("details", { class: "k-menu" }, el("summary", { "aria-label": `Actions for ${s.key}` }, icon("more")), items));
}

// storeName is a store as a reference in a catalog file names it.
function storeName(ref) {
  const [ns, name] = ref.slice(ref.indexOf(":") + 1).split("/");
  return ns === "default" ? name : `${ns}/${name}`;
}

// problem is what to tell people about an answer that failed.
export async function getJSON(fetcher, path) {
  const r = await fetcher(path, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (r.ok) return body;
  const err = new Error(body?.error?.message ?? `HTTP ${r.status}`);
  err.status = r.status;
  err.code = body?.error?.code;
  throw err;
}

export function failed(what, err) {
  if (err.status === 403 || err.status === 409) return el("p", { class: "k-muted", role: "alert" }, err.message);
  const why = err.message.replace(/\.? Try again( soon)?\.?$/, "").replace(/\.$/, "");
  return el("p", { class: "k-error", role: "alert" }, `Couldn't load ${what}: ${why}. Try again.`);
}
