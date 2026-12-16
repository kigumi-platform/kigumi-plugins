// What the Audit page and the Audit tab share: how an event is drawn, a row
// of the list and its details. Everything is set as text, never as markup:
// events hold what people typed.
import { highlight } from "/_kigumi/ui/highlight.js";

export function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

const OUTCOME_TONES = { success: "k-tone-ok", denied: "k-tone-warning", failure: "k-tone-danger" };
const SEVERITY_TONES = { high: "k-tone-warning", critical: "k-tone-danger" };

const timeFormat = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "medium" });
const shortFormat = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" });

export function when(s) {
  const d = new Date(s);
  return Number.isNaN(d.getTime()) ? s : timeFormat.format(d);
}

function nowrap(e) {
  e.style.whiteSpace = "nowrap";
  return e;
}

export function badge(text, tone) {
  return el("span", text, { class: `k-badge ${tone ?? ""}`.trim() });
}

// resourceRef names what an event is about as the store does: an entity
// as kind:namespace/name, else its id.
export function resourceRef(r) {
  if (!r) return "";
  if (r.kind && r.name) return `${r.kind.toLowerCase()}:${r.namespace || "default"}/${r.name}`;
  return r.id || r.type || "";
}

// resourceLabel is what the list shows of it: a ref as it is, else the
// resource's type with its id or name, such as "plugin catalog".
export function resourceLabel(r) {
  const ref = resourceRef(r);
  if (!r || REF.test(ref) || ref.startsWith("sha256:")) return ref;
  return [r.type, r.id || r.name].filter(Boolean).join(" ");
}

const REF = /^([a-z][a-z0-9-]*):([^/]+)\/(.+)$/;
const HASH = /^sha256:[0-9a-f]{20,}$/;

// entityLink links a ref to its catalog page, through the tab's context
// when there is one; anything else is text.
export function entityLink(ref, ctx) {
  const m = REF.exec(ref ?? "");
  if (!m || ["plugin", "anonymous"].includes(m[1])) return breakable(el("span"), ref || "—");
  const href = ctx?.entityPath ? ctx.entityPath(ref) : `/catalog/${m[1]}/${encodeURIComponent(m[2])}/${encodeURIComponent(m[3])}`;
  const a = breakable(el("a", null, { href }), ref);
  if (ctx?.navigate) {
    a.addEventListener("click", (ev) => {
      if (ev.ctrlKey || ev.metaKey || ev.shiftKey || ev.button !== 0) return;
      ev.preventDefault();
      ctx.navigate(href);
    });
  }
  return a;
}

// copyButton copies text, as the shell does for a page's buttons: by the
// code's id on the Audit page, by the text itself in an entity tab, whose
// copy on the page keeps no ids.
function copyButton(text, id, ctx) {
  const b = el("button", null, { type: "button", class: "secondary" });
  if (ctx) b.setAttribute("data-k-copy-text", text);
  else b.setAttribute("data-k-copy", id);
  b.append(icon("copy"), "Copy");
  return b;
}

// icon is one of the shell's icons, drawn from its sprite.
function icon(name) {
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

// breakable puts text in e with a line break allowed after each ":" and
// "/", so a long ref wraps between its parts rather than widen its column.
function breakable(e, text) {
  const parts = text.split(/(?<=[:/])/);
  parts.forEach((p, i) => {
    e.append(p);
    if (i < parts.length - 1) e.append(document.createElement("wbr"));
  });
  return e;
}

export function actorOf(e) {
  const a = e.actor ?? {};
  const via = a.via?.length ? ` via ${a.via.map((h) => h.plugin).join(", ")}` : "";
  return { ref: a.sub || a.type || "", via };
}

// chainBadge says how the event stands in the chain.
export function chainBadge(chain) {
  if (!chain.ok) return badge("broken", "k-tone-danger");
  return chain.signed ? badge("signed", "k-tone-ok") : badge("not signed yet");
}

// row is an event as a table row; open shows its details.
export function row(item, open, ctx) {
  const e = item.event;
  const tr = el("tr");
  const d = new Date(e.time);
  tr.append(
    nowrap(el("td", Number.isNaN(d.getTime()) ? e.time : shortFormat.format(d), { class: "k-meta", title: when(e.time) })),
    el("td").appendChild(el("code", e.type)).parentNode,
  );
  const outcome = el("td");
  outcome.append(badge(e.outcome, OUTCOME_TONES[e.outcome]));
  if (SEVERITY_TONES[e.severity]) outcome.append(" ", badge(e.severity, SEVERITY_TONES[e.severity]));
  // How it stands in the chain, under its outcome.
  const chain = el("div");
  chain.style.marginTop = "0.35rem";
  chain.append(chainBadge(item.chain));
  outcome.append(chain);
  const actor = el("td");
  const a = actorOf(e);
  actor.append(entityLink(a.ref, ctx));
  if (a.via) actor.append(el("span", a.via, { class: "k-meta" }));
  const resource = el("td");
  const label = resourceLabel(e.resource);
  if (!label) {
    resource.append(el("span", "—", { class: "k-muted" }));
  } else if (HASH.test(label)) {
    // A digest is long and has nowhere to break: the list shows its start,
    // the whole one is on hover and in the details.
    resource.append(el("code", `${label.slice(0, 19)}…`, { title: label }));
  } else {
    resource.append(entityLink(label, ctx));
  }
  // A part still too long for its cell breaks rather than widen the table.
  actor.style.overflowWrap = resource.style.overflowWrap = "break-word";
  const more = el("td", null, { class: "k-actions" });
  const b = el("button", "Details", { type: "button", class: "secondary" });
  b.addEventListener("click", () => open(item, tr));
  more.append(b);
  tr.append(outcome, actor, resource, more);
  return tr;
}

export function table(items, open, ctx) {
  const t = el("table", null, { class: "k-middle" });
  const head = el("tr");
  for (const h of ["When", "Type", "Outcome", "Actor", "Resource"]) head.append(el("th", h));
  head.append(el("th", null, { class: "k-actions" }));
  t.append(el("thead").appendChild(head).parentNode);
  const body = el("tbody");
  for (const it of items) body.append(row(it, open, ctx));
  t.append(body);
  // Wide rows scroll in their box, never the page.
  // Set through the CSSOM: the Audit tab is drawn in the catalog's page,
  // where this plugin's stylesheet is not.
  const box = el("div");
  box.style.overflowX = "auto";
  box.append(t);
  return box;
}

// details are an event's fields, its place in the chain and its JSON.
export function details(item, ctx) {
  const e = item.event;
  const wrap = el("div");
  const dl = el("dl");
  const add = (term, value) => {
    if (value == null || value === "") return;
    dl.append(el("dt", term));
    const dd = el("dd");
    dd.append(typeof value === "string" ? document.createTextNode(value) : value);
    dl.append(dd);
  };
  add("When", when(e.time));
  add("Type", el("code", e.type));
  add("Outcome", e.reason ? `${e.outcome}: ${e.reason}` : e.outcome);
  add("Severity", e.severity);
  const a = actorOf(e);
  add("Actor", entityLink(a.ref, ctx));
  if (e.actor?.via?.length) add("Through", e.actor.via.map((h) => h.subject ? `${h.plugin} (${h.subject})` : h.plugin).join(" → "));
  if (e.actor?.groups?.length) add("Groups then", e.actor.groups.join(", "));
  if (e.actor?.credential) add("Credential", [e.actor.credential.type, e.actor.credential.id].filter(Boolean).join(" "));
  if (e.actor?.federation) add("Federated", `${e.actor.federation.subject} from ${e.actor.federation.issuer}`);
  if (e.actor?.withheld?.length) add("Withheld", e.actor.withheld.join(", "));
  const label = resourceLabel(e.resource);
  if (label) add("Resource", entityLink(label, ctx));
  if (e.source?.ip) add("From", [e.source.ip, e.source.userAgent].filter(Boolean).join(" · "));
  if (e.request?.route) add("Request", `${e.request.method ?? ""} ${e.request.route}`.trim());
  if (e.request?.id) add("Request id", el("code", e.request.id));
  if (e.request?.traceId) add("Trace id", el("code", e.request.traceId));
  add("Written by", `${e.emitter?.name ?? "core"} on ${item.instance}, seq ${item.seq}${e.emitter?.reporter ? `, reported by ${e.emitter.reporter}` : ""}`);
  const chain = el("span");
  chain.append(chainBadge(item.chain));
  chain.append(" ", item.chain.ok
    ? (item.chain.signed ? "Its hash matches, it links to the event before, and a verified checkpoint signs it." : "Its hash matches and it links to the event before; the next checkpoint will sign it.")
    : item.chain.problem);
  add("Chain", chain);
  wrap.append(dl);
  const id = `audit-json-${item.instance}-${item.seq}`.replace(/[^A-Za-z0-9_-]/g, "-");
  // As the catalog shows an entity's source: what it is, Copy on the
  // right, and the code below, highlighted.
  const json = JSON.stringify(e, null, 2);
  const head = el("div", null, { class: "k-title" });
  head.append(el("h3", "JSON"), copyButton(json, id, ctx));
  const pre = el("pre");
  const code = el("code", null, { id });
  code.append(highlight(json, "json"));
  pre.append(code);
  wrap.append(head, pre);
  return wrap;
}

