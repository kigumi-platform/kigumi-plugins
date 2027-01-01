// What the Audit page and the Audit tab share: how an event is drawn, a row
// of the list and its details. Everything is set as text, never as markup:
// events hold what people typed.
import { highlight } from "/_kigumi/ui/highlight.js";
import { formatter } from "/_kigumi/ui/time.js";

export function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

const OUTCOME_TONES = { success: "k-tone-ok", denied: "k-tone-warning", failure: "k-tone-danger" };
const SEVERITY_TONES = { high: "k-tone-warning", critical: "k-tone-danger" };

const timeFormat = formatter({ year: "numeric", month: "short", day: "numeric", hour: "numeric", minute: "2-digit", second: "2-digit", timeZoneName: "short" });
const shortFormat = formatter({ month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" });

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
  // A restricted person's pseudonym names no page.
  if (!m || ["plugin", "anonymous"].includes(m[1]) || ref.includes("pseudo:")) return breakable(el("span"), ref || "—");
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

// copyButton copies text, the event as core wrote it, whatever the code
// below shows: the shell copies it, on the page and in an entity tab.
function copyButton(text) {
  const b = el("button", null, { type: "button", class: "secondary", "data-k-copy-text": text });
  b.append(icon("copy"), "Copy");
  return b;
}

// withEmpty is value with every field schema has that it lacks, as null,
// in the schema's order, then any field the schema does not know. An
// object the event lacks is shown with its fields, each null.
export function withEmpty(value, schema, defs = schema.$defs ?? {}) {
  if (schema?.$ref) schema = defs[schema.$ref.replace("#/$defs/", "")] ?? {};
  const props = schema?.properties;
  if (props && (value == null || (typeof value === "object" && !Array.isArray(value)))) {
    const out = {};
    for (const [k, sub] of Object.entries(props)) out[k] = withEmpty(value?.[k] ?? null, sub, defs);
    for (const [k, v] of Object.entries(value ?? {})) if (!(k in out)) out[k] = v;
    return out;
  }
  if (Array.isArray(value) && schema?.items) return value.map((v) => withEmpty(v, schema.items, defs));
  return value;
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
  // The badges keep a gap however the column wraps them; the chain's
  // stands on a line of its own, under the outcome. Styled inline, as the
  // entity tab has none of the page's styles.
  const outcome = el("td");
  const badges = el("div");
  Object.assign(badges.style, { display: "flex", flexWrap: "wrap", gap: "0.35rem", alignItems: "flex-start" });
  badges.append(badge(e.outcome, OUTCOME_TONES[e.outcome]));
  if (SEVERITY_TONES[e.severity]) badges.append(badge(e.severity, SEVERITY_TONES[e.severity]));
  const chain = el("div");
  chain.style.flexBasis = "100%";
  chain.append(chainBadge(item.chain));
  badges.append(chain);
  outcome.append(badges);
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
// changeValue shows a value a change holds: absent as a dash, a string as
// it is, anything else as JSON.
function changeValue(v) {
  if (v === undefined) return el("span", "—", { class: "k-muted" });
  return el("code", typeof v === "string" ? v : JSON.stringify(v));
}

// changesTable shows what an event says changed, before and after.
function changesTable(changes) {
  const table = el("table");
  const head = el("tr");
  head.append(el("th", "Field"), el("th", "Before"), el("th", "After"));
  table.append(el("thead"));
  table.firstChild.append(head);
  const body = el("tbody");
  for (const c of changes) {
    const tr = el("tr");
    tr.append(el("td"));
    tr.firstChild.append(el("code", c.field));
    if (c.redacted || c.truncated) {
      const td = el("td", c.redacted ? "Changed; its values are left out, as the field is sensitive." : "Changed (values too long to record).", { class: "k-muted" });
      td.colSpan = 2;
      tr.append(td);
    } else {
      const before = el("td");
      before.append(changeValue(c.from));
      const after = el("td");
      after.append(changeValue(c.to));
      tr.append(before, after);
    }
    body.append(tr);
  }
  table.append(body);
  return table;
}

// flow shows the path an action took: who acted, each plugin it came
// through, and what it was done to.
function flow(e, ctx) {
  const wrap = el("span");
  const step = (node) => {
    if (wrap.childNodes.length) wrap.append(" → ");
    wrap.append(node);
  };
  step(entityLink(actorOf(e).ref, ctx));
  for (const h of e.actor?.via ?? []) step(el("span", h.plugin, { class: "k-badge", title: h.subject ? `as ${h.subject}` : "" }));
  const label = resourceLabel(e.resource);
  if (label) step(entityLink(label, ctx));
  return wrap;
}

// related lists the events of the same action as item, oldest first, as
// the main list does: each with its Details, the one shown marked.
async function related(item, more, into) {
  const e = item.event;
  const q = new URLSearchParams({ correlation: e.correlationId, limit: "50" });
  try {
    const answer = await more.get(`/events?${q}`);
    if (!answer.items.length) {
      into.replaceChildren(el("p", "None you have access to.", { class: "k-muted" }));
      return;
    }
    const table = el("table");
    const head = el("tr");
    head.append(el("th", "When"), el("th", "Type"), el("th", "Outcome"), el("th"));
    table.append(el("thead"));
    table.firstChild.append(head);
    const body = el("tbody");
    for (const it of [...answer.items].reverse()) {
      const tr = el("tr");
      const type = el("td");
      type.append(el("code", it.event.type));
      const outcome = el("td");
      outcome.append(badge(it.event.outcome, OUTCOME_TONES[it.event.outcome]));
      const act = el("td");
      if (it.instance === item.instance && it.seq === item.seq) {
        act.append(el("span", "This event", { class: "k-muted" }));
      } else {
        const b = el("button", "Details", { type: "button", class: "secondary k-small" });
        b.addEventListener("click", () => more.open(it));
        act.append(b);
      }
      tr.append(el("td", when(it.event.time)), type, outcome, act);
      body.append(tr);
    }
    table.append(body);
    into.replaceChildren(table);
    if (answer.next) into.append(el("p", "Showing the 50 most recent.", { class: "k-meta" }));
  } catch (err) {
    into.replaceChildren(el("p", `Couldn't load them: ${err.message}`, { class: "k-error" }));
  }
}

// details shows an event. more, when given, lets it show the events of the
// same action: get fetches from the audit API, open shows another event.
export function details(item, ctx, more) {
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
  if (item.restricted) {
    wrap.append(el("p", "A person in this event is restricted (GDPR Art. 18): they appear as a pseudonym, and their sessions, addresses and tokens are hidden.", { class: "k-banner k-tone-info" }));
  }
  add("When", when(e.time));
  add("Type", el("code", e.type));
  add("Activity", e.activity);
  add("Outcome", e.reason ? `${e.outcome}: ${e.reason}` : e.outcome);
  add("Severity", e.severity);
  const a = actorOf(e);
  add("Actor", entityLink(a.ref, ctx));
  if (e.actor?.groups?.length) add("Groups then", e.actor.groups.join(", "));
  if (e.actor?.credential) add("Credential", [e.actor.credential.type, e.actor.credential.id].filter(Boolean).join(" "));
  if (e.actor?.federation) add("Federated", `${e.actor.federation.subject} from ${e.actor.federation.issuer}`);
  if (e.actor?.withheld?.length) add("Withheld", e.actor.withheld.join(", "));
  const label = resourceLabel(e.resource);
  if (label) add("Resource", entityLink(label, ctx));
  if (e.resource?.owner) add("Owner then", entityLink(e.resource.owner, ctx));
  if (e.actor?.via?.length) add("Flow", flow(e, ctx));
  if (e.source?.ip) add("From", [e.source.ip, e.source.userAgent].filter(Boolean).join(" · "));
  if (e.request?.route || e.request?.status) {
    const answered = e.request.status ? ` → ${e.request.status}${e.request.durationMs != null ? ` in ${e.request.durationMs} ms` : ""}` : "";
    add("Request", `${e.request.method ?? ""} ${e.request.route ?? ""}`.trim() + answered);
  }
  if (e.request?.id) add("Request id", el("code", e.request.id));
  if (e.request?.traceId) add("Trace id", el("code", e.request.traceId));
  add("Written by", `${e.emitter?.name ?? "core"} on ${item.instance}, seq ${item.seq}${e.emitter?.reporter ? `, reported by ${e.emitter.reporter}` : ""}`);
  const chain = el("span");
  chain.append(chainBadge(item.chain));
  chain.append(" ", item.chain.ok
    ? (item.chain.signed ? "Hash matches, links to the previous event, and is signed by a verified checkpoint." : "Hash matches and links to the previous event; the next checkpoint will sign it.")
    : item.chain.problem);
  add("Chain", chain);
  if (e.correlationId) add("Correlation", el("code", e.correlationId));
  if (more) {
    // How long the store keeps it, and the legal holds that keep it
    // longer, are in the event's own answer, not the list's.
    const kept = el("span", "…", { class: "k-muted" });
    add("Kept until", kept);
    const q = more.entity ? `?${new URLSearchParams({ entity: more.entity })}` : "";
    more.get(`/events/${encodeURIComponent(item.instance)}/${item.seq}${q}`).then((full) => {
      kept.className = "";
      kept.textContent = full.keptUntil ? when(full.keptUntil) : "Per retention policy";
      if (full.holds?.length) {
        kept.append(" ", el("span", "On legal hold", { class: "k-badge k-tone-warning" }),
          ` kept longer by ${full.holds.map((h) => h.reason).join("; ")}`);
      }
    }).catch(() => {
      kept.textContent = "Unknown right now";
    });
  }
  wrap.append(dl);
  if (e.changes?.length) wrap.append(el("h3", "Changes"), changesTable(e.changes));
  if (e.correlationId && more) {
    const head = el("div", null, { class: "k-title" });
    head.append(el("h3", "Related events"));
    if (more.href) head.append(el("a", "Show on the page", { href: more.href(e.correlationId) }));
    const list = el("div");
    list.append(el("p", "Loading…", { class: "k-muted" }));
    wrap.append(head, el("p", "Events with the same correlation id, from one action such as a workflow run, oldest first.", { class: "k-meta" }), list);
    related(item, more, list);
  }
  const id = `audit-json-${item.instance}-${item.seq}`.replace(/[^A-Za-z0-9_-]/g, "-");
  // As the catalog shows an entity's source: what it is, Copy on the
  // right, and the code below, highlighted.
  const json = JSON.stringify(e, null, 2);
  const head = el("div", null, { class: "k-title" });
  const tools = el("div", null, { class: "k-toolbar" });
  const pre = el("pre");
  const code = el("code", null, { id });
  code.append(highlight(json, "json"));
  pre.append(code);
  const written = item.restricted
    ? "A restricted person's values are hidden, so this differs from what core signed. The signed original is in core's audit log and the sinks."
    : "As core wrote and signed it. Fields without a value are left out.";
  const note = el("p", written, { class: "k-meta" });
  if (more) {
    // Every field an event may hold, those this one lacks as null, from
    // the schema the plugin serves; Copy still copies the event itself.
    const toggle = el("button", null, { type: "button", class: "secondary", "aria-pressed": "false" });
    toggle.append(icon("braces"), "Show empty fields");
    toggle.addEventListener("click", async () => {
      const on = toggle.getAttribute("aria-pressed") !== "true";
      toggle.setAttribute("aria-pressed", String(on));
      try {
        more.schema ??= more.get("/schema");
        const shown = on ? JSON.stringify(withEmpty(e, await more.schema), null, 2) : json;
        code.replaceChildren(highlight(shown, "json"));
        note.textContent = on
          ? "Every field an event can have; fields this event doesn't have show as null. Copy copies the event as written."
          : written;
      } catch (err) {
        note.textContent = `Couldn't load the fields: ${err.message}`;
      }
    });
    tools.append(toggle);
  }
  tools.append(copyButton(json));
  head.append(el("h3", "JSON"), tools);
  wrap.append(head, note, pre);
  return wrap;
}

