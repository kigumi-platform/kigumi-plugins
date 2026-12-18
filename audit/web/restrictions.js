// Restrictions on the Audit page, for those with audit.restriction.manage:
// a person's events hidden from the page, searches and exports (GDPR Art.
// 18), nothing deleted. The list, restricting someone after seeing what it
// covers and typing their ref again, and lifting.
import { el, when } from "./render.js";

const api = document.querySelector("script[data-api]").dataset.api;
const listDialog = document.getElementById("audit-restrictions");
const listBody = document.getElementById("audit-restrictions-body");
const placeDialog = document.getElementById("audit-restrict");
const liftDialog = document.getElementById("audit-restrict-lift");
const preview = document.getElementById("audit-restrict-preview");
let lifting = null;

async function call(path, init) {
  const r = await fetch(api + path, {
    ...init,
    headers: { Accept: "application/json", ...(init?.body ? { "Content-Type": "application/json" } : {}) },
  });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

function restrictionsTable(items, active) {
  const t = el("table");
  const head = el("tr");
  for (const h of ["Person", "Reason", "Up to", active ? "Restricted" : "Lifted", ""]) head.append(el("th", h));
  const thead = el("thead");
  thead.append(head);
  const tbody = el("tbody");
  for (const x of items) {
    const tr = el("tr");
    const who = el("td");
    who.append(el("code", x.subject), el("div", x.pseudonym, { class: "k-meta" }));
    const by = el("td", when(active ? x.created : x.lifted));
    by.append(el("div", active ? x.createdBy : `${x.liftedBy}: ${x.liftReason}`, { class: "k-meta" }));
    const act = el("td");
    if (active) {
      const b = el("button", "Lift", { type: "button", class: "secondary k-small" });
      b.addEventListener("click", () => openLift(x));
      act.append(b);
    }
    tr.append(who, el("td", x.reason), el("td", when(x.cutoff)), by, act);
    tbody.append(tr);
  }
  t.append(thead, tbody);
  return t;
}

async function draw() {
  listBody.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
  let page;
  try {
    page = await call("/restrictions");
  } catch (err) {
    listBody.replaceChildren(el("p", `The restrictions cannot be shown (${err.message}).`, { class: "k-error" }));
    return;
  }
  const active = page.items.filter((x) => !x.lifted);
  const lifted = page.items.filter((x) => x.lifted);
  const out = [el("p", "A restriction hides a person in their events and in others' events about them, up to its cutoff, on this page, in searches and in exports, such as when they ask for their data to be erased but the law has the audit trail kept. Nothing is deleted: the signed bundle for auditors, core's audit log and the sinks keep the originals until their retention ends. Restricting and lifting are recorded in the audit trail, naming the person only by the pseudonym.", { class: "k-meta" })];
  const head = el("div", null, { class: "k-title" });
  head.append(el("h3", `Active (${active.length})`));
  const b = el("button", "Restrict a person", { type: "button" });
  b.addEventListener("click", () => {
    placeDialog.querySelector("form").reset();
    placeDialog.querySelector(".k-error").hidden = true;
    preview.textContent = "";
    placeDialog.showModal();
  });
  head.append(b);
  out.push(head, active.length ? restrictionsTable(active, true) : el("p", "Nobody's events are restricted.", { class: "k-muted" }));
  if (lifted.length) {
    const more = el("details");
    more.append(el("summary", `Lifted (${lifted.length})`), restrictionsTable(lifted, false));
    out.push(more);
  }
  listBody.replaceChildren(...out);
}

function openLift(x) {
  lifting = x;
  liftDialog.querySelector("form").reset();
  liftDialog.querySelector(".k-error").hidden = true;
  document.getElementById("audit-restrict-lift-who").textContent = x.subject;
  liftDialog.showModal();
}

// cutoffOf is the end of the chosen day, as the user's own day, or none.
function cutoffOf(v) {
  return v ? new Date(`${v}T23:59:59.999`).toISOString().replace(/\.\d+Z$/, "Z") : "";
}

// What restricting the person would hide, as they are chosen.
async function showPreview() {
  const f = placeDialog.querySelector("form").elements;
  const subject = f.subject.value.trim();
  if (!subject) {
    preview.textContent = "";
    return;
  }
  const q = new URLSearchParams({ subject });
  if (f.cutoff.value) q.set("cutoff", cutoffOf(f.cutoff.value));
  try {
    const p = await call(`/restrictions/preview?${q}`);
    preview.textContent = `Hides ${p.did} events ${subject} did and ${p.about} done to them or what they owned; they will show as ${p.pseudonym}.`;
  } catch (err) {
    preview.textContent = err.message;
  }
}
for (const name of ["subject", "cutoff"]) {
  placeDialog.querySelector(`[name=${name}]`).addEventListener("change", showPreview);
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
  const body = { subject: f.subject.value.trim(), reason: f.reason.value, confirm: f.confirm.value.trim() };
  if (f.cutoff.value) body.cutoff = cutoffOf(f.cutoff.value);
  return call("/restrictions", { method: "POST", body: JSON.stringify(body) });
});

submitted(liftDialog, (f) =>
  call(`/restrictions/${encodeURIComponent(lifting.id)}/lift`, { method: "POST", body: JSON.stringify({ reason: f.reason.value }) }));

document.getElementById("audit-restrictions-close").addEventListener("click", () => listDialog.close());

// restrictionsButton adds Restrictions to the page's actions.
export function restrictionsButton(actions) {
  const b = el("button", "Restrictions", { type: "button", class: "secondary" });
  b.addEventListener("click", () => {
    listDialog.showModal();
    draw();
  });
  actions.prepend(b);
}
