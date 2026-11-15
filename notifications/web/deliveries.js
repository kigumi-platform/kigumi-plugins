// The delivery record, for administrators: each delivery, how it went, and
// trying a failed one again.
import { $, PREFIX, api, el, refName, shell, tabs, time } from "./common.js";

const STATUS = { pending: ["Pending", "k-tone-info"], sent: ["Sent", "k-tone-ok"], failed: ["Failed", "k-tone-danger"], silenced: ["Silenced", ""] };

let next = "";

function to(a) {
  const who = a.name || refName(a.ref);
  const where = a.email || a.destination;
  return [el("div", { title: who }, who), where ? el("div", { class: "sub k-muted", title: where }, where) : null];
}

function status(d) {
  const [label, tone] = STATUS[d.status] ?? [d.status, ""];
  const detail = d.status === "silenced" ? el("a", { href: `${PREFIX}/silences/` }, "by a silence")
    : d.error || d.message || (d.status === "pending" && d.nextAttemptAt ? ["next try ", time(d.nextAttemptAt)] : null);
  return [el("span", { class: `k-badge ${tone}` }, label),
    d.attempts ? el("div", { class: "sub k-muted" }, `${d.attempts} ${d.attempts === 1 ? "try" : "tries"}`) : null,
    detail ? el("div", { class: "sub k-muted answer", title: typeof detail === "string" ? detail : null }, detail) : null];
}

// message draws a channel's preview: an email as an email, anything else
// as headers and a body.
function message(m) {
  const head = m.headers.map((h) => el("div", { class: "mail-row" }, el("span", { class: "mail-key" }, h.name), el("span", {}, h.value)));
  return el("article", { class: `mail ${m.kind === "email" ? "email" : "other"}`, "aria-label": "The message as sent" },
    el("header", { class: "mail-head" }, head), el("pre", { class: "mail-body" }, m.body));
}

// details is what went out and how it went, for the row under a delivery.
// With preview, what went out is the message as the channel sent it.
function details(d, preview) {
  const n = d.notification;
  const item = (term, ...value) => {
    const parts = value.flat(2).filter((v) => v != null && v !== "");
    return parts.length ? [el("dt", {}, term), el("dd", {}, parts)] : [];
  };
  const why = n.reason?.type === "group" ? `Sent to the group ${refName(n.reason.ref)}` : "Sent to them by name";
  return el("dl", { class: "details" },
    preview ? null : item("Title", n.title),
    preview ? null : item("Text", n.body ? el("span", { class: "text" }, n.body) : null),
    preview ? null : item("Link", n.url),
    item("Topic", `${n.topicTitle || n.topic} (${n.plugin}/${n.topic})`),
    item("Severity", n.severity, n.required ? " · required: reaches everyone it is about, whatever they chose" : ""),
    item("Why", why),
    item("Labels", Object.entries(n.labels ?? {}).map(([k, v]) => el("span", { class: "chip" }, `${k}=${v}`))),
    item("To", [d.to.name, d.to.email || d.to.destination, d.to.ref].filter(Boolean).join(" · ")),
    item("Channel", d.provider ? `${d.channel}, by ${d.provider}` : d.channel),
    item("Tries", d.attempts ? `${d.attempts}, the last one's answer below` : null),
    item("Answer", d.message || d.error),
    item("Silenced by", d.silence ? el("a", { href: `${PREFIX}/silences/` }, d.silence) : null),
    item("Next try", d.status === "pending" && d.nextAttemptAt ? time(d.nextAttemptAt) : null),
    item("Recorded", time(d.createdAt), d.updatedAt !== d.createdAt ? [", last changed ", time(d.updatedAt)] : null),
    item("Delivery", el("code", {}, d.id)));
}

function row(d) {
  const n = d.notification;
  const retry = d.status === "failed" && d.provider
    ? el("button", { type: "button", class: "secondary", onclick: () => again(d) }, "Try again") : null;
  const cell = el("td", { colspan: 6 }, details(d));
  const more = el("tr", { class: "more", hidden: true }, cell);
  let previewed = false;
  const toggle = el("button", { type: "button", class: "secondary", "aria-expanded": "false",
    onclick: async () => {
      more.hidden = !more.hidden;
      // The message as the channel sent it, asked for once.
      if (!more.hidden && !previewed && d.provider) {
        previewed = true;
        try {
          const m = await api(`/deliveries/${encodeURIComponent(d.id)}/preview`);
          cell.replaceChildren(message(m), details(d, m));
        } catch {
          // No preview (the channel has none, or cannot now): the fields stay.
        }
      }
      toggle.setAttribute("aria-expanded", String(!more.hidden));
      toggle.textContent = more.hidden ? "Details" : "Hide";
    } }, "Details");
  return [el("tr", {},
    el("td", { class: "fit" }, time(d.createdAt)),
    el("td", { class: "note" }, n.title, el("div", { class: "sub k-muted" }, [n.topicTitle || n.topic, n.plugin].filter(Boolean).join(" · "))),
    el("td", { class: "fit" }, d.channel, d.provider ? el("div", { class: "sub k-muted" }, d.provider) : null),
    el("td", { class: "to" }, to(d.to)),
    el("td", { class: "status" }, status(d)),
    el("td", { class: "k-actions fit" }, toggle, retry)), more];
}

async function again(d) {
  try {
    await api(`/deliveries/${encodeURIComponent(d.id)}/retry`, { method: "POST" });
    shell.notify("It will be tried again shortly.");
    load();
  } catch (err) {
    shell.notify(err.message, "error");
  }
}

async function load(more = false) {
  const f = $("filter");
  const q = new URLSearchParams(Object.entries({ status: f.status.value, channel: f.channel.value, after: more ? next : "" }).filter(([, v]) => v));
  try {
    const page = await api(`/deliveries?${q}`);
    next = page.next;
    const rows = page.items.flatMap(row);
    if (more) $("list").append(...rows);
    else $("list").replaceChildren(...rows);
    $("empty").hidden = page.items.length > 0 || $("list").children.length > 0;
    $("more-row").hidden = !next;
  } catch (err) {
    shell.notify(err.status === 403 ? "Only administrators see the delivery record." : `The delivery record is unavailable (${err.message}).`, "error");
  }
}

async function channels() {
  try {
    const { items } = await api("/channels");
    $("filter").channel.append(...[{ id: "inbox", title: "Inbox" }, ...items].map((c) => el("option", { value: c.id }, c.title || c.id)));
  } catch {
    // The filter keeps only "Any channel".
  }
}

$("filter").addEventListener("change", () => load());
$("filter").addEventListener("submit", (e) => e.preventDefault());
$("more").addEventListener("click", () => load(true));
tabs("deliveries/");
channels();
load();
