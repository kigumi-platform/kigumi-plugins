// The delivery record: each delivery, how it went, and trying a failed one
// again. The viewer's own and their groups', or under /admin/ everyone's.
import { $, ADMIN, PREFIX, api, catalogHref, el, shell, tabs, time } from "./common.js";
import { pager, SIZES } from "/_kigumi/ui/pager.js";

const RELATION = { self: "you", group: "your team" };
const STATUS = { pending: ["Pending", "k-tone-info"], sent: ["Sent", "k-tone-ok"], failed: ["Failed", "k-tone-danger"], silenced: ["Silenced", ""] };

// The page, its size and the filters live in the address, so a link or a
// reload shows the same deliveries.
const SIZE = 50;
const FILTERS = ["scope", "status", "channel"];
const PARAMS = new URLSearchParams(location.search);
let page = Math.max(1, Number.parseInt(PARAMS.get("page"), 10) || 1);
let size = SIZES.includes(Number(PARAMS.get("limit"))) ? Number(PARAMS.get("limit")) : SIZE;

// to is who a delivery went to; on everyone's page, marked when it is the
// viewer's or their team's.
function to(d) {
  const a = d.to;
  const where = a.email || a.destination;
  const mark = ADMIN && RELATION[d.relation] ? el("span", { class: "k-badge mine" }, RELATION[d.relation]) : null;
  return [el("div", {}, el("a", { href: catalogHref(a.ref) }, a.name || refName(a.ref)), mark ? " " : null, mark),
    el("div", { class: "sub k-meta", title: a.ref }, a.ref),
    where ? el("div", { class: "sub k-meta", title: where }, where) : null];
}

// status is a delivery's state, and only what needs a look: when a
// waiting one is tried next, and why it is waiting or failed. The tries
// are on the badge's tooltip; the server's reply only in Details.
function status(d) {
  const [label, tone] = STATUS[d.status] ?? [d.status, ""];
  const tip = [d.attempts ? `${d.attempts} ${d.attempts === 1 ? "try" : "tries"}` : "not tried yet", d.error].filter(Boolean).join(" · ");
  const badge = el("span", { class: `k-badge ${tone}`, title: tip }, label);
  const error = d.error ? el("div", { class: "sub k-meta answer", title: d.error }, d.error) : null;
  switch (d.status) {
  case "pending":
    return [badge, d.nextAttemptAt && d.attempts ? el("div", { class: "sub k-meta" }, "next try ", time(d.nextAttemptAt)) : null, error];
  case "failed":
    return [badge, error];
  case "silenced":
    if (d.mute) {
      return [el("span", { class: `k-badge ${tone}`, title: "Held back by the group's mute" }, label),
        el("div", { class: "sub k-meta" }, el("a", { href: catalogHref(d.mute.split(" ")[0]) }, d.mute.includes(" routes[") ? "by its route's schedule" : "by the group's mute"))];
    }
    return [el("span", { class: `k-badge ${tone}`, title: "Held back by a silence" }, label),
      el("div", { class: "sub k-meta" }, el("a", { href: `${PREFIX}/silences/` }, "by a silence"))];
  }
  return badge;
}

// card draws a delivery as the message that went out, like a mail
// client: the subject, who from and to with "More details" unfolding the
// delivery's facts, then the text. m is the channel's preview; without one
// the card is made from the notification's fields.
function card(d, m) {
  const n = d.notification;
  const header = (name) => m?.headers.find((h) => h.name.toLowerCase() === name)?.value;
  const subject = header("subject") ?? n.title;
  const from = header("from");
  const to = header("to") ?? [d.to.name ? `${d.to.name} (${d.to.ref})` : d.to.ref, d.to.email || d.to.destination].filter(Boolean).join(" · ");
  const body = m ? m.body : [n.body, n.url ? `Open it in kigumi: ${n.url}` : null].filter(Boolean).join("\n\n");
  const item = (term, ...value) => {
    const parts = value.flat(2).filter((v) => v != null && v !== "");
    return parts.length ? [el("dt", {}, term), el("dd", {}, parts)] : [];
  };
  const why = n.reason?.type === "group" ? `sent to the group ${n.reason.ref}` : "sent to them by name";
  // Headers the card does not show above, such as a request's.
  const shown = ["subject", "from", "to"];
  const facts = el("dl", { class: "mail-facts" },
    item("Topic", `${n.topicTitle || n.topic} (${n.plugin}/${n.topic})`),
    item("Why", why, n.required ? "; required, so it reaches everyone it is about whatever they chose" : ""),
    item("Severity", n.severity),
    item("Labels", Object.entries(n.labels ?? {}).map(([k, v]) => el("span", { class: "chip" }, `${k}=${v}`))),
    item("Recipient", d.to.ref),
    item("Channel", d.provider ? `${d.channel}, by ${d.provider}` : d.channel),
    item("Route", d.route),
    (m?.headers ?? []).filter((h) => !shown.includes(h.name.toLowerCase())).flatMap((h) => item(h.name, h.value)),
    item("Tries", d.attempts ? String(d.attempts) : "none yet"),
    item("Server reply", d.message || d.error),
    item("Next try", d.status === "pending" && d.nextAttemptAt ? time(d.nextAttemptAt) : null),
    item("Silenced by", d.silence ? el("a", { href: `${PREFIX}/silences/` }, d.silence) : null),
    item("Muted by", d.mute ? el("a", { href: catalogHref(d.mute.split(" ")[0]) }, d.mute) : null),
    item("Recorded", time(d.createdAt), d.updatedAt !== d.createdAt ? [", changed ", time(d.updatedAt)] : null),
    item("Delivery", el("code", {}, d.id)));
  return el("article", { class: `mail ${!m || m.kind === "email" ? "email" : "other"}`, "aria-label": "The message as sent" },
    el("header", { class: "mail-head" },
      el("div", { class: "mail-top" }, el("h3", { class: "mail-subject" }, subject), el("span", { class: "mail-when" }, time(n.at || d.createdAt))),
      from ? el("div", { class: "mail-line" }, el("span", { class: "mail-key" }, "From"), from) : null,
      el("div", { class: "mail-line" }, el("span", { class: "mail-key" }, "To"), to),
      el("details", { class: "mail-more" }, el("summary", {}, "More details"), facts)),
    el("pre", { class: "mail-body" }, body || "(no text)"));
}

function row(d) {
  const n = d.notification;
  const retry = d.canRetry
    ? el("button", { type: "button", class: "secondary", onclick: () => again(d) }, "Try again") : null;
  const cell = el("td", { colspan: 6 }, card(d));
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
          cell.replaceChildren(card(d, m));
        } catch {
          // No preview (the channel has none, or cannot now): the fields stay.
        }
      }
      toggle.setAttribute("aria-expanded", String(!more.hidden));
      toggle.textContent = more.hidden ? "Details" : "Hide";
    } }, "Details");
  return [el("tr", {},
    el("td", { class: "fit" }, time(d.createdAt)),
    el("td", { class: "note" }, n.title, el("div", { class: "sub k-meta" }, [n.topicTitle || n.topic, n.plugin].filter(Boolean).join(" · "))),
    el("td", { class: "fit" }, d.channel, d.provider ? el("div", { class: "sub k-meta" }, d.provider) : null),
    el("td", { class: "to" }, to(d)),
    el("td", { class: "status" }, status(d)),
    el("td", { class: "k-actions fit" }, toggle, retry)), more];
}

async function again(d) {
  try {
    await api(`/deliveries/${encodeURIComponent(d.id)}/retry`, { method: "POST" });
    shell.notify("It will be retried shortly.");
    load();
  } catch (err) {
    shell.notify(err.message, "error");
  }
}

function filters() {
  const f = $("filter");
  return Object.entries({ scope: ADMIN ? f.scope.value : "", status: f.status.value, channel: f.channel.value }).filter(([, v]) => v);
}

function remember() {
  const url = new URL(location.href);
  for (const k of [...FILTERS, "page", "limit"]) url.searchParams.delete(k);
  for (const [k, v] of filters()) url.searchParams.set(k, v);
  if (page > 1) url.searchParams.set("page", String(page));
  if (size !== SIZE) url.searchParams.set("limit", String(size));
  history.replaceState(history.state, "", url);
}

// load shows page p of the deliveries the filters keep.
async function load(p = page) {
  const q = new URLSearchParams([...filters(), ["limit", String(size)]]);
  if (p > 1) q.set("offset", String((p - 1) * size));
  try {
    const answer = await api(`/deliveries?${q}`);
    const total = typeof answer.total === "number" ? answer.total : answer.items.length;
    // A page past the end, such as from an old link: the last there is.
    if (p > 1 && answer.items.length === 0 && total > 0) return load(Math.ceil(total / size));
    page = p;
    remember();
    $("list").replaceChildren(...answer.items.flatMap(row));
    $("empty").hidden = answer.items.length > 0;
    $("pager").replaceChildren(answer.items.length === 0 ? "" : pager({
      page, pages: Math.max(1, Math.ceil(total / size)), start: (page - 1) * size, count: answer.items.length, total, size,
      label: "Pages of deliveries",
      on: {
        page: (n) => load(n).then(() => $("filter").scrollIntoView({ block: "start" })),
        size: (n) => {
          size = n;
          load(1);
        },
      },
    }));
  } catch (err) {
    shell.notify(err.status === 403 ? "Only administrators see everyone's deliveries." : `Couldn't load deliveries: ${err.message}`, "error");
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

$("filter").addEventListener("change", () => load(1));
$("filter").addEventListener("submit", (e) => e.preventDefault());
if (ADMIN) {
  $("lede").textContent = "Every delivery to a channel other than the inbox, and each inbox copy a silence held back, newest first. Yours and your teams' are marked.";
  $("filter").scope.hidden = false;
}
tabs(ADMIN ? "admin/deliveries/" : "deliveries/");
// The filters from the address, once the channels are there to choose.
await channels();
for (const k of FILTERS) {
  const select = $("filter")[k];
  const v = PARAMS.get(k);
  if (v && [...select.options].some((o) => o.value === v)) select.value = v;
}
load();
