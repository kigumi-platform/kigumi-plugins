// The API tokens page: the user's own tokens (create, rename, revoke), or with
// data-all every user's, for those who may manage tokens.
await customElements.whenDefined("kigumi-shell");
const shell = document.querySelector("kigumi-shell");
const app = document.getElementById("app");
const $ = (id) => document.getElementById(id);
const PREFIX = app.dataset.prefix;
const ALL = app.dataset.all === "true";
const API = "/api" + PREFIX + "/tokens";
const DAY = 86400000;

function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null) continue;
    if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v);
  }
  n.append(...kids.filter((k) => k != null));
  return n;
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
const dtf = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
const df = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });

function relative(d) {
  const s = (d.getTime() - Date.now()) / 1000;
  if (Math.abs(s) < 120) return "Just now";
  const units = [["year", 31536000], ["month", 2592000], ["day", 86400], ["hour", 3600], ["minute", 60]];
  const [unit, size] = units.find(([, n]) => Math.abs(s) >= n) || ["minute", 60];
  return rtf.format(Math.round(s / size), unit);
}

function when(iso, { rel = false, never = "" } = {}) {
  const d = iso ? new Date(iso) : null;
  if (!d || isNaN(d)) return never ? el("span", { class: "k-muted" }, never) : "";
  return el("time", { datetime: d.toISOString(), title: dtf.format(d) }, rel ? relative(d) : df.format(d));
}

async function api(method, query = "", body) {
  const init = { method, headers: { Accept: "application/json" }, credentials: "same-origin" };
  if (body !== undefined) {
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const res = await fetch(API + query, init);
  let data = null;
  try { data = await res.json(); } catch { /* 204, or not JSON */ }
  return { status: res.status, body: data };
}

function failed(r) {
  const msg = r.body?.error?.message;
  shell.notify(msg ? String(msg) : "That did not work (HTTP " + r.status + "). Try again.", "error");
}

const isPath = (p) => typeof p === "string" && p.startsWith("/") && !p.startsWith("//");

// signIn sends someone not signed in to the sign-in page, back here after.
async function signIn() {
  try {
    const me = await (await fetch("/_kigumi/me", { headers: { Accept: "application/json" } })).json();
    if (isPath(me.login)) {
      const sep = me.login.includes("?") ? "&" : "?";
      location.assign(me.login + sep + "next=" + encodeURIComponent(location.pathname + location.search));
      return true;
    }
  } catch { /* fall through to the message */ }
  return false;
}

// agent names a User-Agent shortly: the browser for browsers, else the
// first product, such as curl/8.5.0.
function agent(ua) {
  if (!ua) return "";
  const browser = [["Edg/", "Edge"], ["OPR/", "Opera"], ["Firefox/", "Firefox"], ["Chrome/", "Chrome"], ["Safari/", "Safari"]]
    .find(([k]) => ua.includes(k));
  if (ua.startsWith("Mozilla/") && browser) return browser[1];
  return ua.split(" ")[0];
}

function lastUsed(it) {
  const at = when(it.lastUsed, { rel: true, never: "Never" });
  const from = it.lastFrom;
  if (!from?.ip) return at;
  const ua = agent(from.userAgent);
  return el("div", { class: "who" }, at,
    el("span", { class: "k-muted", title: from.userAgent ? String(from.userAgent) : null },
      String(from.ip) + (ua ? " · " + ua : "")));
}

function expiry(it) {
  const d = new Date(it.expires);
  if (it.expired) return el("span", { class: "k-badge k-tone-danger", title: dtf.format(d) }, "Expired");
  const soon = d.getTime() - Date.now() < 7 * DAY;
  const t = when(it.expires, { rel: true });
  return soon ? el("span", { class: "k-badge k-tone-warning", title: dtf.format(d) }, "Expires " + relative(d)) : t;
}

async function revoke(it, reload) {
  const label = it.name ? "“" + it.name + "”" : it.hint + "…";
  const ok = await shell.confirm({
    title: "Revoke " + label + "?",
    message: "Anything using this token loses access at once. This cannot be undone.",
    confirm: "Revoke", tone: "danger",
  });
  if (!ok) return;
  const r = await api("DELETE", "/" + encodeURIComponent(it.id));
  if (r.status !== 204 && r.status !== 404) { failed(r); return; }
  shell.notify("Revoked " + label + ".", "ok");
  reload();
}

function icon(id) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("aria-hidden", "true");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "/_kigumi/ui/icons.svg#" + id);
  svg.append(use);
  return svg;
}

// nameCell shows a token's name, with a pencil to rename it on the user's
// own tokens.
function nameCell(it, reload) {
  const name = it.name ? el("span", {}, String(it.name)) : el("span", { class: "k-muted" }, "Unnamed");
  const badge = it.readOnly ? el("span", { class: "k-badge", title: "Can look things up but not change anything" }, "Read only") : null;
  if (ALL) return el("td", {}, el("div", { class: "name" }, name, badge));
  const cell = el("td", {});
  const edit = el("button", { type: "button", class: "edit",
    "aria-label": it.name ? "Rename " + it.name : "Name this token",
    title: it.name ? "Rename" : "Add a name" }, icon("i-edit"));
  edit.addEventListener("click", () => rename(it, cell, reload));
  cell.append(el("div", { class: "name" }, name, edit, badge));
  return cell;
}

// rename turns a row's name into a field: Enter or Save keeps it, Escape or
// Cancel puts the name back.
function rename(it, cell, reload) {
  const input = el("input", { type: "text", maxlength: "64", value: it.name || "",
    placeholder: "Unnamed", "aria-label": "Token name" });
  const shown = cell.firstChild;
  let busy = false;
  const done = () => {
    cell.replaceChildren(shown);
    shown.querySelector("button.edit").focus();
  };
  const save = async () => {
    if (busy) return;
    const name = input.value.trim();
    if (name === (it.name || "")) { done(); return; }
    busy = true;
    const r = await api("PATCH", "/" + encodeURIComponent(it.id), { name });
    busy = false;
    if (r.status !== 200) { failed(r); input.focus(); return; }
    shell.notify(name ? "Renamed to “" + name + "”." : "Name removed.", "ok");
    await reload();
    document.querySelector('tr[data-id="' + CSS.escape(it.id) + '"] button.edit')?.focus();
  };
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter") { e.preventDefault(); save(); }
    if (e.key === "Escape") { e.preventDefault(); done(); }
  });
  cell.replaceChildren(el("div", { class: "rename" }, input,
    el("button", { type: "button", onclick: save }, "Save"),
    el("button", { type: "button", class: "secondary", onclick: done }, "Cancel")));
  input.focus();
  input.select();
}

// render shows items, after the rows already shown when more is set.
function render(items, reload, more = false) {
  const table = $("list"), status = $("status"), body = table.querySelector("tbody");
  const any = items.length > 0 || (more && body.rows.length > 0);
  table.hidden = !any;
  status.hidden = any;
  status.textContent = any ? "" : ALL ? (FILTERED ? "No tokens match." : "No tokens.") : "You have no API tokens.";
  body[more ? "append" : "replaceChildren"](...items.map((it) => el("tr", { "data-id": it.id },
    ALL ? el("td", {}, el("div", { class: "who" },
      el("span", {}, String(it.owner?.name || it.owner?.sub || "")),
      it.owner?.name ? el("span", { class: "k-muted" }, String(it.owner.sub)) : null)) : null,
    nameCell(it, reload),
    el("td", {}, el("code", {}, String(it.hint) + "…")),
    el("td", {}, when(it.created)),
    el("td", {}, expiry(it)),
    el("td", {}, lastUsed(it)),
    el("td", { class: "k-actions" }, el("button", { type: "button", class: "secondary", onclick: () => revoke(it, reload) }, "Revoke")),
  )));
}

// The admin list's filters, from the page's URL.
const PARAMS = new URLSearchParams(location.search);
const FILTERED = ["user", "q", "status"].some((k) => PARAMS.get(k));

// load shows the first page of tokens; with cursor, the page after the
// rows shown.
async function load(cursor) {
  let query = "";
  if (ALL) {
    const q = new URLSearchParams();
    const user = PARAMS.get("user");
    if (user) q.set("user", user);
    else q.set("all", "true");
    for (const k of ["q", "status"]) if (PARAMS.get(k)) q.set(k, PARAMS.get(k));
    if (cursor) q.set("cursor", cursor);
    query = "?" + q;
  }
  const r = await api("GET", query);
  const status = $("status");
  if (r.status === 401 && await signIn()) return null;
  if (r.status !== 200 || !Array.isArray(r.body?.items)) {
    status.hidden = false;
    status.textContent = r.body?.error?.message ? String(r.body.error.message) : "API tokens are unavailable. Try reloading in a moment.";
    $("list").hidden = true;
    return null;
  }
  render(r.body.items, () => load(), Boolean(cursor));
  if (ALL) {
    const more = $("more");
    more.hidden = typeof r.body.next !== "string";
    more.onclick = async () => {
      more.disabled = true;
      await load(r.body.next);
      more.disabled = false;
    };
  }
  return r.body;
}

// ---- your tokens ----

function setupMine(first) {
  const form = $("create"), created = $("created");
  const limits = first.limits;
  const select = form.elements.days;
  const choices = [...new Set([7, 30, 60, 90, 180, 365, limits.defaultLifetimeDays, limits.maxLifetimeDays])]
    .filter((d) => d >= 1 && d <= limits.maxLifetimeDays).sort((a, b) => a - b);
  select.replaceChildren(...choices.map((d) => el("option", { value: String(d), selected: d === limits.defaultLifetimeDays ? "" : null },
    d + (d === 1 ? " day" : " days") + " (" + df.format(new Date(Date.now() + d * DAY)) + ")")));

  // The page shows whether the user may make tokens; the list says so too,
  // in case that changed since.
  $("new").hidden = !first.create;
  $("no-create").hidden = first.create;
  $("new").addEventListener("click", () => {
    form.hidden = false;
    created.hidden = true;
    form.elements.name.focus();
  });
  $("cancel").addEventListener("click", () => { form.hidden = true; form.reset(); });
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const btn = form.querySelector("button[type=submit]");
    btn.disabled = true;
    const r = await api("POST", "", { name: form.elements.name.value.trim(), expiresInDays: Number(select.value),
      readOnly: form.elements.readOnly.checked });
    btn.disabled = false;
    if (r.status !== 201 || typeof r.body?.token !== "string") { failed(r); return; }
    form.hidden = true;
    form.reset();
    $("secret").textContent = r.body.token;
    $("example").textContent = "curl -H 'Authorization: Bearer " + r.body.token + "' " + location.origin + "/_kigumi/me";
    created.hidden = false;
    created.scrollIntoView({ block: "nearest" });
    load();
  });
}

// ---- every user's tokens ----

// setupLookup finds a token by its value, such as one found leaked, and
// offers to revoke it.
function setupLookup() {
  const form = $("lookup"), found = $("found");
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const token = form.elements.token.value.trim();
    if (!token) return;
    const r = await api("POST", "/lookup", { token });
    if (r.status !== 200) { found.hidden = true; failed(r); return; }
    const it = r.body;
    const row = (k, v) => [el("dt", {}, k), el("dd", {}, v)];
    found.replaceChildren(
      el("dl", {},
        ...row("Owner", String(it.owner?.name ? it.owner.name + " (" + it.owner.sub + ")" : it.owner?.sub || "")),
        ...row("Name", it.name ? String(it.name) : el("span", { class: "k-muted" }, "Unnamed")),
        ...row("Token", el("code", {}, String(it.hint) + "…")),
        ...row("Expires", expiry(it)),
        ...row("Last used", lastUsed(it))),
      el("button", { type: "button", class: "danger", onclick: () => revoke(it, () => {
        found.hidden = true;
        form.reset();
        load();
      }) }, "Revoke"));
    found.hidden = false;
  });
}

function setupAll() {
  setupLookup();
  const filter = $("filter");
  const user = PARAMS.get("user");
  if (user) filter.elements.user.value = user;
  filter.elements.q.value = PARAMS.get("q") || "";
  filter.elements.status.value = PARAMS.get("status") || "";
  filter.elements.status.addEventListener("change", () => filter.requestSubmit());
  // Leave empty filters out of the URL.
  filter.addEventListener("formdata", (ev) => {
    for (const [k, v] of [...ev.formData]) if (!v) ev.formData.delete(k);
  });
  filter.addEventListener("kigumi:pick", () => filter.requestSubmit());
  const all = $("revoke-user");
  all.hidden = !user;
  all.addEventListener("click", async () => {
    const ok = await shell.confirm({
      title: "Revoke all of " + user + "'s tokens?",
      message: "Everything using their tokens loses access at once. This cannot be undone.",
      confirm: "Revoke all", tone: "danger",
    });
    if (!ok) return;
    all.disabled = true;
    const r = await api("DELETE", "?user=" + encodeURIComponent(user));
    all.disabled = false;
    if (r.status !== 200) { failed(r); return; }
    shell.notify("Revoked " + r.body.revoked + " token" + (r.body.revoked === 1 ? "" : "s") + ".", "ok");
    load();
  });
}

const first = await load();
if (ALL) setupAll();
else if (first) setupMine(first);
else $("new").hidden = true;
