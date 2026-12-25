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
const placeAgain = document.getElementById("audit-restrict-again");
let lifting = null;
let replacing = null; // the lost restriction being placed again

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
    listBody.replaceChildren(el("p", `Couldn't load restrictions: ${err.message}`, { class: "k-error" }));
    return;
  }
  const active = page.items.filter((x) => !x.lifted);
  const lifted = page.items.filter((x) => x.lifted);
  const out = [el("p", "A restriction hides a person in their own events and in events about them, up to a cutoff, on this page, in searches and in exports. Use it when someone asks for their data to be erased but the law requires keeping the audit trail. Nothing is deleted: the signed bundle for auditors, core's audit log and the sinks keep the originals until their retention ends. Restricting and lifting are recorded in the audit trail under the pseudonym only.", { class: "k-meta" })];
  const head = el("div", null, { class: "k-title" });
  head.append(el("h3", `Active (${active.length})`));
  const b = el("button", "Restrict a person", { type: "button" });
  b.addEventListener("click", () => openPlace(null));
  head.append(b);
  if (page.lost.length) out.push(...lostSection(page.lost));
  out.push(head, active.length ? restrictionsTable(active, true) : el("p", "No restrictions.", { class: "k-muted" }));
  if (lifted.length) {
    const more = el("details");
    more.append(el("summary", `Lifted (${lifted.length})`), restrictionsTable(lifted, false));
    out.push(more);
  }
  listBody.replaceChildren(...out);
}

// lostSection lists the restrictions the store lost, which hide nobody
// until each is placed again.
function lostSection(items) {
  const t = el("table");
  const head = el("tr");
  for (const h of ["Reason", "Up to", "Restricted", ""]) head.append(el("th", h));
  const thead = el("thead");
  thead.append(head);
  const tbody = el("tbody");
  for (const x of items) {
    const tr = el("tr");
    const why = el("td", x.reason);
    why.append(el("div", x.pseudonym, { class: "k-meta" }));
    const by = el("td", when(x.created));
    by.append(el("div", x.createdBy, { class: "k-meta" }));
    const act = el("td");
    const b = el("button", "Place again", { type: "button", class: "secondary k-small" });
    b.addEventListener("click", () => openPlace(x));
    act.append(b);
    tr.append(why, el("td", when(x.cutoff)), by, act);
    tbody.append(tr);
  }
  t.append(thead, tbody);
  return [
    el("h3", `Lost (${items.length})`),
    el("p", "These people's events show unmasked. The audit store lost their restrictions. Restore it from a backup, or place each one again. The audit log doesn't name the person, so use the reason to find who it was.", { class: "k-error" }),
    t,
  ];
}

function openPlace(lost) {
  replacing = lost;
  const form = placeDialog.querySelector("form");
  form.reset();
  placeDialog.querySelector(".k-error").hidden = true;
  preview.textContent = "";
  placeAgain.hidden = !lost;
  if (lost) {
    placeAgain.textContent = `Replaces the lost restriction "${lost.reason}". Leave the date empty to keep its cutoff, ${when(lost.cutoff)}.`;
    form.elements.reason.value = lost.reason;
  }
  placeDialog.showModal();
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
  else if (replacing) q.set("cutoff", replacing.cutoff);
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
  if (replacing) body.replaces = replacing.id;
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
