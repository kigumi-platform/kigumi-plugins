// The delivery record, for administrators: each delivery, how it went, and
// trying a failed one again.
import { $, PREFIX, api, el, refName, shell, tabs, time } from "./common.js";

const STATUS = { pending: ["Pending", "k-tone-info"], sent: ["Sent", "k-tone-ok"], failed: ["Failed", "k-tone-danger"], silenced: ["Silenced", ""] };

let next = "";

function to(a) {
  const who = a.name || refName(a.ref);
  const where = a.email || a.destination;
  return [who, where ? el("div", { class: "sub k-muted" }, where) : null];
}

function status(d) {
  const [label, tone] = STATUS[d.status] ?? [d.status, ""];
  const detail = d.status === "silenced" ? el("a", { href: `${PREFIX}/silences/` }, "by a silence")
    : d.error || d.message || (d.status === "pending" && d.nextAttemptAt ? ["next try ", time(d.nextAttemptAt)] : null);
  return [el("span", { class: `k-badge ${tone}` }, label),
    d.attempts ? el("div", { class: "sub k-muted" }, `${d.attempts} ${d.attempts === 1 ? "try" : "tries"}`) : null,
    detail ? el("div", { class: "sub k-muted" }, detail) : null];
}

function row(d) {
  const n = d.notification;
  const retry = d.status === "failed" && d.provider
    ? el("button", { type: "button", class: "secondary", onclick: () => again(d) }, "Try again") : null;
  return el("tr", {},
    el("td", {}, time(d.createdAt)),
    el("td", {}, n.title, el("div", { class: "sub k-muted" }, [n.topicTitle || n.topic, n.plugin].filter(Boolean).join(" · "))),
    el("td", {}, d.channel, d.provider ? el("div", { class: "sub k-muted" }, d.provider) : null),
    el("td", {}, to(d.to)),
    el("td", {}, status(d)),
    el("td", { class: "k-actions" }, retry));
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
    const rows = page.items.map(row);
    if (more) $("list").append(...rows);
    else $("list").replaceChildren(...rows);
    $("empty").hidden = $("list").children.length > 0;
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
