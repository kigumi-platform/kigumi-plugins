// The API tokens page: the user's own tokens (create, rename, revoke), with
// data-accounts the tokens of a service account the user's group owns, or
// with data-all every user's, for those who may manage tokens.
import { pager } from "/_kigumi/ui/pager.js";

await customElements.whenDefined("kigumi-shell");
const shell = document.querySelector("kigumi-shell");
const app = document.getElementById("app");
const $ = (id) => document.getElementById(id);
const PREFIX = app.dataset.prefix;
const ALL = app.dataset.all === "true";
const ACCOUNTS = app.dataset.accounts === "true";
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

// recentSignIn answers whether the user signed in recently enough for an
// action that asks for that; if not, it offers to sign in again, coming back
// to this page with hash, and answers false.
async function recentSignIn(what, hash = "") {
  try {
    const me = await (await fetch("/_kigumi/me", { headers: { Accept: "application/json" } })).json();
    if (me.user?.recentSignIn) return true;
  } catch { /* let the server decide */ return true; }
  return reauth(what, hash);
}

async function reauth(what, hash = "") {
  const ok = await shell.confirm({
    title: "Confirm it's you",
    message: "To " + what + ", sign in again. You come back here after.",
    confirm: "Sign in again",
  });
  if (ok) location.assign("/_kigumi/reauth?next=" + encodeURIComponent(location.pathname + location.search + hash));
  return false;
}

function failed(r) {
  if (r.body?.error?.code === "recent_sign_in_required") { reauth("go on"); return; }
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
    el("span", { class: "k-meta", title: from.userAgent ? String(from.userAgent) : null },
      String(from.ip) + (ua ? " · " + ua : "")));
}

// ENDINGS name why a token ended.
const ENDINGS = { revoked: "Revoked", leaked: "Leaked", expired: "Expired", unused: "Unused", removed: "Account removed",
  replaced: "Replaced by a new sign-in", "signed-out": "Signed out" };

// ended says how a token ended: why, when and who revoked it.
function ended(it) {
  const e = it.ended, d = new Date(e.at);
  const by = e.by ? " by " + String(e.by) : "";
  return el("div", { class: "who" },
    el("span", { class: "k-badge k-tone-danger", title: dtf.format(d) + by }, ENDINGS[e.reason] || String(e.reason)),
    el("span", { class: "k-meta", title: dtf.format(d) }, relative(d) + by));
}

// expiry says when a token in force expires, or stops unless it is used
// before, warning a week ahead; for an ended token, how it ended.
function expiry(it) {
  if (it.ended) return ended(it);
  const d = new Date(it.expires);
  const idle = it.idleUntil ? new Date(it.idleUntil) : null;
  if (idle && !isNaN(idle) && idle.getTime() - Date.now() < 7 * DAY) {
    return el("span", { class: "k-badge k-tone-warning", title: "Unless it is used by " + dtf.format(idle) }, "Stops " + relative(idle) + " unless used");
  }
  // An exchanged token lasts minutes by design: its end is no warning.
  if (it.federated) return el("span", { class: "k-meta", title: dtf.format(d) }, "Expires " + relative(d).toLowerCase());
  const soon = d.getTime() - Date.now() < 7 * DAY;
  const t = soon ? el("span", { class: "k-badge k-tone-warning", title: dtf.format(d) }, "Expires " + relative(d)) : when(it.expires, { rel: true });
  if (!idle || isNaN(idle)) return t;
  return el("div", { class: "who" }, t, el("span", { class: "k-meta", title: dtf.format(idle) }, "Stops if unused until " + df.format(idle)));
}

// revoke ends a token after asking, as leaked when the user ticks so;
// leaked starts ticked for a token found by its value, as a leaked one is.
// A shell without confirm checkboxes answers a boolean, the box unticked.
async function revoke(it, reload, leaked = false) {
  const label = it.name ? "“" + it.name + "”" : it.hint + "…";
  const answer = await shell.confirm({
    title: "Revoke " + label + "?",
    message: "Anything using this token loses access at once. This cannot be undone.",
    confirm: "Revoke", tone: "danger",
    checkbox: { label: "It leaked, or may have been seen by others", checked: leaked },
  });
  const ok = typeof answer === "boolean" ? { confirmed: answer, checked: false } : answer;
  if (!ok.confirmed) return;
  ok.leaked = ok.checked;
  const r = await api("DELETE", "/" + encodeURIComponent(it.id) + (ok.leaked ? "?reason=leaked" : ""));
  // Not found or ended already: it does not work either way.
  if (r.status !== 204 && r.status !== 404 && r.status !== 409) { failed(r); return; }
  shell.notify((ok.leaked ? "Revoked " + label + " as leaked." : "Revoked " + label + "."), "ok");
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

// accessBadge marks a token limited to reading, or to some plugins or
// permissions; a full-access token has none.
function accessBadge(it) {
  const scopes = Array.isArray(it.scopes) ? it.scopes : [], perms = Array.isArray(it.permissions) ? it.permissions : [];
  if (!scopes.length && !perms.length) return null;
  if (scopes.length === 1 && scopes[0] === "*:read" && !perms.length) {
    return el("span", { class: "k-badge", title: "Can look things up but not change anything" }, "Read only");
  }
  const title = [scopes.length ? "Plugins: " + scopes.join(", ") : "", perms.length ? "Permissions: " + perms.join(", ") : ""]
    .filter(Boolean).join("\n");
  return el("span", { class: "k-badge", title }, "Limited");
}

// ownerActive says when a token's owner was last active, and warns when
// their tokens have stopped, or stop within a week, for want of it.
function ownerActive(a) {
  if (!a) return null;
  if (!a.lastActive) {
    return el("span", { class: "k-badge k-tone-danger", title: "Their tokens do not work until they sign in" }, "Owner must sign in");
  }
  const until = a.until ? new Date(a.until) : null;
  const last = el("span", { class: "k-meta", title: dtf.format(new Date(a.lastActive)) }, "Active " + relative(new Date(a.lastActive)).toLowerCase());
  if (!until || isNaN(until)) return last;
  const left = until.getTime() - Date.now();
  if (left <= 0) {
    return el("div", {}, el("span", { class: "k-badge k-tone-danger", title: "Inactive since " + dtf.format(new Date(a.lastActive)) + "; their tokens work again once they sign in" }, "Owner must sign in"));
  }
  if (left < 7 * DAY) {
    return el("div", { class: "who" }, last, el("span", { class: "k-badge k-tone-warning", title: "Unless they sign in, or their sign-in provider confirms them, by " + dtf.format(until) }, "Tokens stop " + relative(until)));
  }
  return last;
}

// nameCell shows a token's name, with a pencil to rename it on the user's
// own tokens.
function nameCell(it, reload) {
  const name = it.name ? el("span", {}, String(it.name)) : el("span", { class: "k-muted" }, "Unnamed");
  const badge = accessBadge(it);
  // Who made it, when not its owner, as for a service account's token.
  const maker = it.createdBy && it.owner && it.createdBy.sub !== it.owner.sub
    ? el("span", { class: "k-muted" }, "Made by " + String(it.createdBy.name || it.createdBy.sub)) : null;
  // The command-line tool it was made for, by signing it in.
  const tool = it.client?.host
    ? el("span", { class: "k-meta" }, "Signed in from the command line on " + String(it.client.host)) : null;
  // The platform token it was exchanged for, by a CI job: the claims its
  // trust rule matched say which pipeline.
  const fed = it.federated ? exchangedBy(it.federated) : null;
  if (ALL || it.ended) return el("td", {}, el("div", { class: "name" }, name, badge), maker, tool, fed);
  const cell = el("td", {});
  const edit = el("button", { type: "button", class: "edit",
    "aria-label": it.name ? "Rename " + it.name : "Name this token",
    title: it.name ? "Rename" : "Add a name" }, icon("i-edit"));
  edit.addEventListener("click", () => rename(it, cell, reload));
  cell.append(el("div", { class: "name" }, name, edit, badge));
  if (maker) cell.append(maker);
  if (tool) cell.append(tool);
  if (fed) cell.append(fed);
  return cell;
}

// exchangedBy describes a token a CI job exchanged its platform's token
// for: the issuer and what the rule matched, the platform's subject on
// hover.
function exchangedBy(f) {
  const claims = Object.entries(f.claims || {}).map(([k, v]) => [String(k), String(v)]);
  const title = ["Exchanged by " + String(f.issuer) + (f.rule ? ", rule " + String(f.rule) : ""),
    ...claims.map(([k, v]) => k + ": " + v), f.sub ? "subject: " + String(f.sub) : ""].filter(Boolean).join("\n");
  // The issuer stays whole; the pipeline may break after / and @, so a
  // narrow column breaks there rather than inside a name.
  const breakable = (text) => text.split(/(?<=[\/@])/).flatMap((t, i) => i ? [el("wbr"), t] : [t]);
  return el("span", { class: "k-meta exchanged", title },
    el("span", { class: "part" }, "via " + String(f.issuer)), el("span", { class: "part" }, ...breakable(pipeline(claims))));
}

// pipeline says which pipeline a token's claims name, briefly: repository
// at branch or tag, as GitHub's and GitLab's tokens say them; else the
// claims' values.
function pipeline(claims) {
  const c = Object.fromEntries(claims);
  const repo = c.repository || c.project_path;
  const ref = (c.ref || "").replace(/^refs\/(heads|tags)\//, "");
  if (repo) return repo + (ref ? "@" + ref : "");
  return claims.map(([, v]) => v).join(" · ");
}

// rename turns a row's name into a field: Enter or Save keeps it, Escape or
// Cancel puts the name back.
function rename(it, cell, reload) {
  const input = el("input", { type: "text", maxlength: "64", value: it.name || "",
    placeholder: "Unnamed", "aria-label": "Token name" });
  const kids = [...cell.childNodes], shown = kids[0];
  let busy = false;
  const done = () => {
    cell.replaceChildren(...kids);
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

// render shows items, after the rows already shown when more is set. On
// the user's own page, ended tokens go to the closed Ended section.
function render(items, reload) {
  if (!ALL) {
    const gone = items.filter((it) => it.ended);
    items = items.filter((it) => !it.ended);
    $("ended-box").hidden = gone.length === 0;
    $("ended-count").textContent = String(gone.length);
    $("ended").querySelector("tbody").replaceChildren(...gone.map((it) => el("tr", { "data-id": it.id },
      nameCell(it, reload),
      el("td", {}, el("code", {}, String(it.hint) + "…")),
      el("td", {}, when(it.created)),
      el("td", {}, ended(it)),
      el("td", {}, lastUsed(it)))));
  }
  const table = $("list"), status = $("status"), body = table.querySelector("tbody");
  const any = items.length > 0;
  table.hidden = !any;
  status.hidden = any;
  status.textContent = any ? "" : ALL ? (FILTERED ? "No tokens match." : "No tokens.") : ACCOUNTS ? "No one has made a token for this service account." : "You have no API tokens.";
  body.replaceChildren(...items.map((it) => el("tr", { "data-id": it.id },
    ALL ? el("td", {}, el("div", { class: "who" },
      el("span", {}, String(it.owner?.name || it.owner?.sub || "")),
      it.owner?.name ? el("span", { class: "k-meta" }, String(it.owner.sub)) : null,
      ownerActive(it.owner?.active))) : null,
    nameCell(it, reload),
    el("td", {}, el("code", {}, String(it.hint) + "…")),
    el("td", {}, when(it.created)),
    el("td", {}, expiry(it)),
    el("td", {}, lastUsed(it)),
    el("td", { class: "k-actions" }, it.ended ? null : el("button", { type: "button", class: "secondary", onclick: () => revoke(it, reload) }, "Revoke")),
  )));
}

// The admin list's filters, from the page's URL.
const PARAMS = new URLSearchParams(location.search);
const FILTERED = ["user", "q", "status", "kind", "origin"].some((k) => PARAMS.get(k));

// ACCOUNT is the service account whose tokens the page shows, once chosen.
let ACCOUNT = "";
const forAccount = (sep = "?") => ACCOUNT ? sep + "account=" + encodeURIComponent(ACCOUNT) : "";

// Every user's tokens come in pages, the page and its size kept in the
// address so a link or a reload shows the same page.
const SIZE = 50;
let page = Math.max(1, Number.parseInt(PARAMS.get("page"), 10) || 1);
let size = [25, 50, 100, 200].includes(Number(PARAMS.get("limit"))) ? Number(PARAMS.get("limit")) : SIZE;

function remember() {
  const url = new URL(location.href);
  if (page > 1) url.searchParams.set("page", String(page));
  else url.searchParams.delete("page");
  if (size !== SIZE) url.searchParams.set("limit", String(size));
  else url.searchParams.delete("limit");
  history.replaceState(history.state, "", url);
  // New filters start at page 1, of the size chosen.
  const keep = $("filter")?.elements.limit;
  if (keep) {
    keep.value = String(size);
    keep.disabled = size === SIZE;
  }
}

// load shows the page of tokens; every user's on page p, when given.
async function load(p = page) {
  let query = "";
  if (ALL) {
    const q = new URLSearchParams();
    const user = PARAMS.get("user");
    if (user) q.set("user", user);
    else q.set("all", "true");
    if (PARAMS.get("q")) q.set("q", PARAMS.get("q"));
    if (!user && PARAMS.get("kind")) q.set("kind", PARAMS.get("kind"));
    // People's tokens unless the filter asks for CI jobs' too, or only:
    // a busy pipeline makes one each run.
    const origin = PARAMS.get("origin") || "made";
    if (origin !== "any") q.set("origin", origin);
    // Tokens in force unless the filter says ended, or any.
    const status = PARAMS.get("status") || "active";
    if (status !== "all") q.set("status", status);
    q.set("limit", String(size));
    if (p > 1) q.set("offset", String((p - 1) * size));
    query = "?" + q;
  }
  // The account's own list is the tokens people made; CI jobs' come
  // summed up by trust rule below it.
  if (ACCOUNTS) query = forAccount() + "&origin=made";
  const r = await api("GET", query);
  const status = $("status");
  if (r.status === 401 && await signIn()) return null;
  if (r.status !== 200 || !Array.isArray(r.body?.items)) {
    status.hidden = false;
    status.textContent = r.body?.error?.message ? String(r.body.error.message) : "API tokens are unavailable. Try reloading in a moment.";
    $("list").hidden = true;
    return null;
  }
  const total = typeof r.body.total === "number" ? r.body.total : r.body.items.length;
  // A page emptied, such as by revoking its last token: the last there is.
  if (ALL && p > 1 && r.body.items.length === 0 && total > 0) return load(Math.ceil(total / size));
  page = p;
  render(r.body.items, () => load());
  if (ACCOUNTS) renderCI(r.body.federation, () => load());
  if (ALL) {
    remember();
    $("pager").replaceChildren(r.body.items.length === 0 ? "" : pager({
      page, pages: Math.max(1, Math.ceil(total / size)), start: (page - 1) * size, count: r.body.items.length, total, size,
      label: "Pages of tokens",
      on: {
        page: (n) => load(n).then(() => $("list").scrollIntoView({ block: "start" })),
        size: (n) => {
          size = n;
          load(1);
        },
      },
    }));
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

  // When the user's tokens stop unless kigumi knows them active again.
  const until = first.activeUntil ? new Date(first.activeUntil) : null;
  if (until && !isNaN(until)) {
    const line = $("active-until");
    line.replaceChildren("Your tokens keep working while kigumi knows you are still a user here: when you sign in, or when your sign-in provider confirms you. If it cannot tell by ",
      el("time", { datetime: until.toISOString(), title: dtf.format(until) }, df.format(until)),
      ", your tokens stop until you sign in again.");
    line.hidden = false;
  }

  // The page shows whether the user may make tokens; the list says so too,
  // in case that changed since.
  $("new").hidden = !first.create;
  $("no-create").hidden = first.create;
  const open = () => {
    form.hidden = false;
    created.hidden = true;
    form.elements.name.focus();
  };
  $("new").addEventListener("click", async () => {
    if (await recentSignIn("make an API token", "#new")) open();
  });
  // Back from signing in again to make a token.
  if (location.hash === "#new" && first.create) {
    history.replaceState(null, "", location.pathname + location.search);
    open();
  }
  $("cancel").addEventListener("click", () => { form.hidden = true; form.reset(); $("custom").hidden = true; });
  for (const radio of form.elements.access) {
    radio.addEventListener("change", () => {
      $("custom").hidden = form.elements.access.value !== "custom";
      if (!$("custom").hidden) loadChoices();
    });
  }
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const btn = form.querySelector("button[type=submit]");
    btn.disabled = true;
    const access = chosenAccess(form);
    if (!access) { btn.disabled = false; return; }
    const body = { name: form.elements.name.value.trim(), expiresInDays: Number(select.value), ...access };
    if (ACCOUNT) body.account = ACCOUNT;
    const r = await api("POST", "", body);
    btn.disabled = false;
    if (r.status !== 201 || typeof r.body?.token !== "string") { failed(r); return; }
    form.hidden = true;
    form.reset();
    $("custom").hidden = true;
    $("secret").textContent = r.body.token;
    $("example").textContent = "curl -H 'Authorization: Bearer " + r.body.token + "' " + location.origin + "/_kigumi/me";
    created.hidden = false;
    created.scrollIntoView({ block: "nearest" });
    load();
  });
}

// CORE_PLUGIN is the plugin name kigumi declares its own permissions under.
const CORE_PLUGIN = "kigumi";

// The levels a token may have on a plugin, as scope suffixes.
const LEVELS = [["", "None"], ["read", "Read"], ["write", "Read and write"]];

let choices = null; // the custom access choices, once loaded

// loadChoices fills the custom access choices: the plugins with an API the
// user may use, kigumi's own, and the permissions the user may limit a
// token to. A failure leaves the choice to try again.
async function loadChoices() {
  if (choices) return choices;
  const body = $("custom").querySelector("tbody");
  body.replaceChildren(el("tr", {}, el("td", { colspan: "2", class: "k-muted" }, "Loading…")));
  const [apis, access] = await Promise.all([
    fetch("/_kigumi/apis", { headers: { Accept: "application/json" } }).then((r) => r.ok ? r.json() : null).catch(() => null),
    api("GET", "/access" + forAccount()),
  ]);
  if (!Array.isArray(apis?.items) || access.status !== 200) {
    body.replaceChildren(el("tr", {}, el("td", { colspan: "2", class: "k-muted" }, "Cannot load the plugins now. Pick Custom again to retry.")));
    return null;
  }
  const plugins = new Map();
  for (const d of apis.items) {
    if (typeof d.plugin !== "string" || d.group === "core" || d.base === "/api" + PREFIX) continue;
    if (!plugins.has(d.plugin) || d.group === "plugin") plugins.set(d.plugin, String(d.title || d.plugin));
  }
  const rows = [...plugins].sort((a, b) => a[1].localeCompare(b[1]));
  rows.push(["core", "Core API", "Your sign-in sessions"], ["*", "Everything else", "Plugins not listed here, and any added later"]);
  body.replaceChildren(...rows.map(([name, title, note]) => el("tr", {},
    el("td", {}, title, el("span", { class: "k-meta" }, note || name)),
    el("td", {}, el("select", { "data-plugin": name, "aria-label": "Access to " + title },
      ...LEVELS.map(([v, label]) => el("option", { value: v }, label)))))));

  const perms = Array.isArray(access.body?.permissions) ? access.body.permissions : null;
  const box = $("perms");
  box.hidden = !perms?.length;
  if (perms?.length) {
    // A permission is grouped under the plugin that declares it, and needs
    // that plugin's row above (kigumi's own, core's) to be of use.
    const titleOf = (plugin) => plugin === CORE_PLUGIN ? "Core API" : plugins.get(plugin) || String(plugin);
    const rowOf = (plugin) => plugin === CORE_PLUGIN ? "core" : plugins.has(plugin) ? String(plugin) : "*";
    const groups = new Map();
    for (const p of perms) {
      if (!groups.has(p.plugin)) groups.set(p.plugin, []);
      groups.get(p.plugin).push(p);
    }
    const list = box.querySelector(".perm-list");
    list.replaceChildren(...[...groups].sort((a, b) => titleOf(a[0]).localeCompare(titleOf(b[0]))).flatMap(([plugin, ps]) => {
      const title = titleOf(plugin), row = rowOf(plugin);
      const where = row === "*" ? "Everything else" : title;
      return [
        el("h3", { "data-group": String(plugin) }, el("label", {},
          el("input", { type: "checkbox", class: "group", "aria-label": "All " + title + " permissions" }), title)),
        ...ps.map((p) => el("label", { "data-search": (p.name + " " + p.description).toLowerCase(), "data-group": String(plugin), "data-row": row },
          el("input", { type: "checkbox", value: String(p.name) }),
          el("span", {}, String(p.description || p.name),
            p.some ? el("span", { class: "k-meta" }, ACCOUNTS ? " — only where the account has it" : " — only where you have it") : null,
            el("code", {}, String(p.name)),
            el("span", { class: "unreachable", hidden: "" }, "Needs access to " + where + " above to be of use")))),
      ];
    }));
    list.addEventListener("change", (ev) => {
      if (ev.target.classList.contains("group")) {
        for (const c of list.querySelectorAll(`label[data-group="${CSS.escape(ev.target.closest("h3").dataset.group)}"] input`)) c.checked = ev.target.checked;
      }
      refreshPerms();
    });
    $("custom").querySelector("tbody").addEventListener("change", refreshPerms);
    $("create").addEventListener("reset", () => setTimeout(refreshPerms));
    refreshPerms();
    const filter = box.querySelector("input[type=search]");
    filter.addEventListener("input", () => {
      const q = filter.value.trim().toLowerCase();
      for (const l of list.querySelectorAll("label[data-search]")) l.hidden = Boolean(q) && !l.dataset.search.includes(q);
      for (const h of list.querySelectorAll("h3")) {
        let n = h.nextElementSibling, any = false;
        for (; n && n.tagName === "LABEL"; n = n.nextElementSibling) any ||= !n.hidden;
        h.hidden = !any;
      }
    });
  }
  choices = { max: access.body.maxScopes };
  return choices;
}

// refreshPerms counts the ticked permissions, marks each group's tick as
// all, some or none, and flags the ticked ones whose plugin the token cannot
// reach as set above.
function refreshPerms() {
  const list = $("perms").querySelector(".perm-list");
  const level = (row) => $("custom").querySelector(`select[data-plugin="${CSS.escape(row)}"]`)?.value || "";
  let n = 0;
  for (const l of list.querySelectorAll("label[data-row]")) {
    const on = l.querySelector("input").checked;
    n += on;
    l.querySelector(".unreachable").hidden = !on || Boolean(level(l.dataset.row) || level("*"));
  }
  for (const h of list.querySelectorAll("h3[data-group]")) {
    const all = [...list.querySelectorAll(`label[data-group="${CSS.escape(h.dataset.group)}"] input`)];
    const on = all.filter((c) => c.checked).length, g = h.querySelector("input");
    g.checked = on > 0 && on === all.length;
    g.indeterminate = on > 0 && on < all.length;
  }
  $("perm-count").textContent = n ? n + " selected" : "";
}

// chosenAccess answers the scopes and permissions the form asks for, or
// says why it cannot and answers null.
function chosenAccess(form) {
  switch (form.elements.access.value) {
    case "read": return { scopes: ["*:read"] };
    case "custom": break;
    default: return {};
  }
  if (!choices) { shell.notify("The plugins have not loaded yet.", "error"); return null; }
  const scopes = [...$("custom").querySelectorAll("select[data-plugin]")]
    .filter((s) => s.value).map((s) => s.dataset.plugin + ":" + s.value);
  const permissions = [...$("perms").querySelectorAll(".perm-list input:checked")].map((c) => c.value);
  if (!scopes.length && !permissions.length) {
    shell.notify("Choose what the token may reach, or pick Full access.", "error");
    return null;
  }
  if (scopes.length > choices.max || permissions.length > choices.max) {
    shell.notify("A token takes at most " + choices.max + " plugins and " + choices.max + " permissions.", "error");
    return null;
  }
  return { scopes, permissions };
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
        ...(it.createdBy && it.createdBy.sub !== it.owner?.sub ? row("Made by", String(it.createdBy.name ? it.createdBy.name + " (" + it.createdBy.sub + ")" : it.createdBy.sub)) : []),
        ...row("Name", it.name ? String(it.name) : el("span", { class: "k-muted" }, "Unnamed")),
        ...row("Token", el("code", {}, String(it.hint) + "…")),
        ...row("Access", accessBadge(it) || "Full access"),
        ...row(it.ended ? "Ended" : "Expires", expiry(it)),
        ...row("Last used", lastUsed(it))),
      it.ended ? null : el("button", { type: "button", class: "danger", onclick: () => revoke(it, () => {
        found.hidden = true;
        form.reset();
        load();
      }, true) }, "Revoke"));
    found.hidden = false;
  });
}

function setupAll() {
  setupLookup();
  const filter = $("filter");
  const user = PARAMS.get("user");
  const account = user?.startsWith("serviceaccount:");
  // Whose tokens: the picker shows people, or service accounts, of whom
  // there may be hundreds; only the shown one is sent.
  const kind = filter.elements.kind;
  kind.value = account ? "serviceaccount" : PARAMS.get("kind") || "";
  const pickers = () => {
    for (const p of filter.querySelectorAll("kigumi-picker")) {
      const on = p.dataset.kind === (kind.value === "serviceaccount" ? "serviceaccount" : "user");
      p.hidden = !on;
      p.querySelector("input").disabled = !on;
    }
  };
  pickers();
  kind.addEventListener("change", () => {
    $("pick-user").value = $("pick-account").value = "";
    pickers();
    filter.requestSubmit();
  });
  if (user) $(account ? "pick-account" : "pick-user").value = user;
  filter.elements.q.value = PARAMS.get("q") || "";
  filter.elements.status.value = PARAMS.get("status") || "";
  filter.elements.status.addEventListener("change", () => filter.requestSubmit());
  filter.elements.origin.value = PARAMS.get("origin") || "";
  filter.elements.origin.addEventListener("change", () => filter.requestSubmit());
  // Leave empty filters out of the URL.
  filter.addEventListener("formdata", (ev) => {
    for (const [k, v] of [...ev.formData]) if (!v) ev.formData.delete(k);
  });
  filter.addEventListener("kigumi:pick", () => filter.requestSubmit());
  const all = $("revoke-user");
  all.hidden = !user;
  all.textContent = account ? "Revoke all of this account's tokens" : "Revoke all of this user's tokens";
  all.addEventListener("click", async () => {
    const ok = await shell.confirm({
      title: "Revoke all of " + user + "'s tokens?",
      message: account ? "Every pipeline using this account's tokens loses access at once. This cannot be undone."
        : "Everything using their tokens loses access at once. This cannot be undone.",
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

// ---- service accounts' tokens ----

// renderCI shows the account's trust rules, with the tokens CI jobs hold
// under each: how many, the latest job, and each one on request; a rule's
// tokens, or all of them, are revoked at once, as when a pipeline is
// compromised. Hidden when the site takes no CI tokens.
function renderCI(fed, reload) {
  const section = $("ci");
  section.hidden = !fed;
  if (!fed) return;
  const rules = Array.isArray(fed.rules) ? fed.rules : [];
  const status = $("ci-status"), table = $("ci-rules");
  table.hidden = rules.length === 0;
  status.textContent = rules.length === 0
    ? (fed.rulesKnown ? "No CI job may act as this account: its spec.federation has no trust rules." : "The account's trust rules cannot be read now.")
    : fed.inForce + " token" + (fed.inForce === 1 ? "" : "s") + " in force, of at most " + fed.maxInForce + " at once." + (fed.rulesKnown ? "" : " The rules cannot be read now: only those with tokens are listed.");
  const all = $("ci-revoke");
  all.hidden = !fed.inForce;
  all.textContent = "Revoke all " + fed.inForce + " in force";
  all.onclick = () => revokeCI(null, fed.inForce, reload);
  table.querySelector("tbody").replaceChildren(...rules.flatMap((rule) => {
    const row = el("tr", {},
      el("td", {}, el("div", { class: "who" },
        el("span", {}, String(rule.rule)),
        el("span", { class: "k-meta" }, "by " + String(rule.issuer) + (rule.maxLifetimeMinutes ? ", " + rule.maxLifetimeMinutes + " min" : "")),
        rule.problem ? el("span", { class: "k-meta problem" }, String(rule.problem)) : null,
        rule.inCatalog === false && fed.rulesKnown ? el("span", { class: "k-meta problem" }, "No longer in the catalog: accepts no new jobs") : null)),
      el("td", {}, el("div", { class: "claims" }, ...Object.entries(rule.claims || {}).map(([k, vs]) =>
        el("code", {}, String(k) + " = " + (Array.isArray(vs) ? vs.map(String).join(" | ") : String(vs)))))),
      el("td", {}, el("div", { class: "who" },
        el("span", {}, rule.inForce + " in force"),
        el("span", { class: "k-meta" }, rule.exchanged + " in the last " + fed.historyDays + (fed.historyDays === 1 ? " day" : " days")))),
      el("td", {}, rule.last ? el("div", { class: "who" },
        when(rule.last.at, { rel: true }),
        el("span", { class: "k-meta", title: rule.last.sub ? "subject: " + String(rule.last.sub) : "" }, pipeline(Object.entries(rule.last.claims || {})))) : el("span", { class: "k-muted" }, "Never")),
      el("td", { class: "k-actions" }));
    const jobs = el("tr", { class: "jobs", hidden: "" }, el("td", { colspan: "5" }));
    const actions = row.lastChild;
    if (rule.exchanged) {
      const toggle = el("button", { type: "button", class: "secondary", "aria-expanded": "false" }, "Tokens");
      toggle.addEventListener("click", async () => {
        const open = toggle.getAttribute("aria-expanded") !== "true";
        toggle.setAttribute("aria-expanded", String(open));
        jobs.hidden = !open;
        if (open) await showJobs(rule.rule, jobs.firstChild, reload);
      });
      actions.append(toggle);
    }
    if (rule.inForce) {
      actions.append(" ", el("button", { type: "button", class: "secondary", onclick: () => revokeCI(rule.rule, rule.inForce, reload) }, "Revoke"));
    }
    return [row, jobs];
  }));
}

// showJobs lists the tokens CI jobs hold under rule, newest first.
async function showJobs(rule, cell, reload) {
  cell.replaceChildren(el("p", { class: "k-muted" }, "Loading…"));
  const r = await api("GET", forAccount() + "&origin=exchanged&rule=" + encodeURIComponent(rule));
  if (r.status !== 200 || !Array.isArray(r.body?.items)) {
    cell.replaceChildren(el("p", { class: "k-muted" }, r.body?.error?.message ? String(r.body.error.message) : "The tokens are unavailable now."));
    return;
  }
  cell.replaceChildren(el("table", { class: "k-middle" },
    el("thead", {}, el("tr", {}, el("th", {}, "Job"), el("th", {}, "Token"), el("th", {}, "Created"), el("th", {}, "Expires"), el("th", {}, "Last used"), el("th", { class: "k-actions", "aria-label": "Actions" }))),
    el("tbody", {}, ...r.body.items.map((it) => el("tr", { "data-id": it.id },
      el("td", {}, it.federated ? exchangedBy(it.federated) : null),
      el("td", {}, el("code", {}, String(it.hint) + "…")),
      el("td", {}, when(it.created)),
      el("td", {}, expiry(it)),
      el("td", {}, lastUsed(it)),
      el("td", { class: "k-actions" }, it.ended ? null : el("button", { type: "button", class: "secondary", onclick: () => revoke(it, reload) }, "Revoke")))))));
}

// revokeCI ends the tokens CI jobs hold for the account: rule's, or all.
async function revokeCI(rule, count, reload) {
  const what = count + " token" + (count === 1 ? "" : "s");
  const ok = await shell.confirm({
    title: rule ? "Revoke " + rule + "'s " + what + "?" : "Revoke all " + what + " CI jobs hold?",
    message: (rule ? "Jobs running under this rule" : "Every job running as this account") + " lose access at once; new jobs still get tokens while the rule accepts them. To stop that, change the account's spec.federation in the catalog.",
    confirm: "Revoke", tone: "danger",
  });
  if (!ok) return;
  const r = await api("DELETE", "?user=" + encodeURIComponent(ACCOUNT) + "&origin=exchanged" + (rule ? "&rule=" + encodeURIComponent(rule) : ""));
  if (r.status !== 200) { failed(r); return; }
  shell.notify("Revoked " + r.body.revoked + " token" + (r.body.revoked === 1 ? "" : "s") + ".", "ok");
  reload();
}

// chooseAccount lists the service accounts the user may act for and picks
// the one in the URL, or the first; it answers false when there is none.
async function chooseAccount() {
  const r = await api("GET", "/accounts");
  const status = $("status");
  if (r.status === 401 && await signIn()) return false;
  if (r.status !== 200 || !Array.isArray(r.body?.items)) {
    status.textContent = r.body?.error?.message ? String(r.body.error.message) : "Service accounts are unavailable. Try reloading in a moment.";
    return false;
  }
  const items = r.body.items;
  if (!items.length) {
    status.textContent = "None of your groups own a service account. One is added to the catalog as a ServiceAccount entity, owned by a group.";
    return false;
  }
  const bar = $("account-bar"), select = bar.elements.account;
  select.replaceChildren(...items.map((a) => el("option", { value: String(a.sub) },
    a.name ? String(a.name) + " (" + String(a.sub).slice("serviceaccount:".length) + ")" : String(a.sub))));
  const wanted = PARAMS.get("account");
  ACCOUNT = items.some((a) => a.sub === wanted) ? wanted : String(items[0].sub);
  select.value = ACCOUNT;
  select.addEventListener("change", () => {
    PARAMS.set("account", select.value);
    location.search = "?" + PARAMS;
  });
  bar.hidden = false;
  return true;
}

// showAccount says who owns the account the page shows.
function showAccount(first) {
  const a = first.account;
  if (!a) return;
  $("account-info").textContent = "Owned by " + String(a.owner) + "; its members manage its tokens.";
}

if (ACCOUNTS && !(await chooseAccount())) {
  $("status").hidden = false;
} else {
  const first = await load();
  if (ALL) setupAll();
  else if (first) {
    if (ACCOUNTS) showAccount(first);
    setupMine(first);
  } else $("new").hidden = true;
}
