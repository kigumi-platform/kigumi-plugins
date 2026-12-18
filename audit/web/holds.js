// Legal holds on the Audit page: core's, through core's API. The list, for
// those with core.audit.hold.read, and placing and releasing holds, for
// those with core.audit.hold.manage. A hold keeps the events it covers, in
// core's log and in the audit sinks, whatever the retention says, until
// released.
import { el, when } from "./render.js";

const api = "/_kigumi/audit";
const listDialog = document.getElementById("audit-holds");
const listBody = document.getElementById("audit-holds-body");
const placeDialog = document.getElementById("audit-hold-place");
const releaseDialog = document.getElementById("audit-hold-release");
let manage = false;
let releasing = null;

async function call(path, init) {
  const r = await fetch(api + path, {
    ...init,
    headers: { Accept: "application/json", ...(init?.body ? { "Content-Type": "application/json" } : {}) },
  });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

// covers says in words which events a hold keeps.
function covers(h) {
  const parts = [];
  if (h.actor) parts.push(["Actor", h.actor]);
  if (h.resource) parts.push(["Resource", h.resource]);
  if (h.type) parts.push(["Type", h.type]);
  if (h.correlationId) parts.push(["Action", h.correlationId]);
  const out = el("div");
  if (parts.length === 0) out.append(el("strong", "Every event"));
  for (const [k, v] of parts) {
    const line = el("div");
    line.append(`${k} `, el("code", v));
    out.append(line);
  }
  if (h.from || h.to) {
    out.append(el("div", `${h.from ? `From ${when(h.from)}` : "Until"}${h.from && h.to ? " to " : " "}${h.to ? when(h.to) : "now on"}`, { class: "k-meta" }));
  }
  return out;
}

function holdsTable(items, active) {
  const t = el("table");
  const head = el("tr");
  for (const h of ["Reason", "Covers", active ? "Placed" : "Released", active ? "Review by" : "Why released", ""]) head.append(el("th", h));
  const thead = el("thead");
  thead.append(head);
  const tbody = el("tbody");
  for (const h of items) {
    const tr = el("tr");
    tr.append(el("td", h.reason), el("td", null));
    tr.lastChild.append(covers(h));
    if (active) {
      const placed = el("td", when(h.created));
      placed.append(el("div", h.createdBy, { class: "k-meta" }));
      const review = el("td", h.reviewBy ? new Date(h.reviewBy).toLocaleDateString(undefined, { dateStyle: "medium" }) : "—");
      if (h.reviewBy && new Date(h.reviewBy) < new Date()) review.append(" ", el("span", "Review overdue", { class: "k-badge k-tone-warning" }));
      const act = el("td");
      if (manage) {
        const b = el("button", "Release", { type: "button", class: "secondary k-small" });
        b.addEventListener("click", () => openRelease(h));
        act.append(b);
      }
      tr.append(placed, review, act);
    } else {
      const released = el("td", when(h.released));
      released.append(el("div", h.releasedBy, { class: "k-meta" }));
      tr.append(released, el("td", h.releaseReason), el("td"));
    }
    tbody.append(tr);
  }
  t.append(thead, tbody);
  return t;
}

async function draw() {
  listBody.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
  let page;
  try {
    page = await call("/holds");
  } catch (err) {
    listBody.replaceChildren(el("p", `The holds cannot be shown (${err.message}).`, { class: "k-error" }));
    return;
  }
  manage = page.manage;
  const active = page.items.filter((h) => !h.released);
  const released = page.items.filter((h) => h.released);
  const out = [el("p", "A legal hold keeps the events it covers, in core's audit log and in the audit sinks, whatever their retention says, until it is released, such as while a lawsuit or an investigation needs them. Placing and releasing are recorded in the audit trail.", { class: "k-meta" })];
  const head = el("div", null, { class: "k-title" });
  head.append(el("h3", `Active (${active.length})`));
  if (manage) {
    const b = el("button", "Place a hold", { type: "button" });
    b.addEventListener("click", () => {
      placeDialog.querySelector("form").reset();
      placeDialog.querySelector(".k-error").hidden = true;
      placeDialog.showModal();
    });
    head.append(b);
  }
  out.push(head, active.length ? holdsTable(active, true) : el("p", "No active holds: retention deletes events as it says.", { class: "k-muted" }));
  if (released.length) {
    const more = el("details");
    more.append(el("summary", `Released (${released.length})`), holdsTable(released, false));
    out.push(more);
  }
  listBody.replaceChildren(...out);
}

function openRelease(h) {
  releasing = h;
  const form = releaseDialog.querySelector("form");
  form.reset();
  releaseDialog.querySelector(".k-error").hidden = true;
  document.getElementById("audit-hold-release-what").textContent = h.reason;
  releaseDialog.showModal();
}

// submitted sends a dialog's form, shows its error or closes it and redraws.
function submitted(dialog, send) {
  const form = dialog.querySelector("form");
  const error = dialog.querySelector(".k-error");
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const button = form.querySelector("button[type=submit]");
    button.disabled = true;
    try {
      await send(form.elements);
      dialog.close();
      draw();
    } catch (err) {
      error.textContent = err.message;
      error.hidden = false;
    } finally {
      button.disabled = false;
    }
  });
  dialog.querySelector("[data-cancel]").addEventListener("click", () => dialog.close());
}

submitted(placeDialog, (f) => {
  const body = { reason: f.reason.value };
  for (const k of ["actor", "resource", "type", "correlationId"]) if (f[k].value.trim()) body[k] = f[k].value.trim();
  // Dates as the user's own days: from local midnight to local midnight.
  const day = (v) => new Date(`${v}T00:00:00`).toISOString();
  if (f.from.value) body.from = day(f.from.value);
  if (f.to.value) body.to = day(f.to.value);
  if (f.reviewBy.value) body.reviewBy = day(f.reviewBy.value);
  return call("/holds", { method: "POST", body: JSON.stringify(body) });
});

submitted(releaseDialog, (f) =>
  call(`/holds/${encodeURIComponent(releasing.id)}/release`, { method: "POST", body: JSON.stringify({ reason: f.reason.value }) }));

document.getElementById("audit-holds-close").addEventListener("click", () => listDialog.close());

// holdsButton adds Legal holds to the page's actions, for those core lets
// see them.
export async function holdsButton(actions) {
  const r = await fetch(`${api}/holds`, { headers: { Accept: "application/json" } }).catch(() => null);
  if (!r?.ok) return;
  const b = el("button", null, { type: "button", class: "secondary" });
  b.append("Legal holds");
  b.addEventListener("click", () => {
    listDialog.showModal();
    draw();
  });
  actions.prepend(b);
}
