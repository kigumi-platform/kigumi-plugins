// The silences page: the viewer's silences, their groups' and the global
// ones, to change or end theirs, and a form for a new one, filled from the
// address ("Silence" on a notification opens it with that sender, topic and
// labels) or from a past one. Under /admin/, everyone's, and new ones for
// everyone.
import { $, ADMIN, MATCHERS, access, api, catalogHref, el, refName, shell, tabs, time } from "./common.js";
import { pager } from "/_kigumi/ui/pager.js";
import { fromInput, timeZone, toInput, zoneName } from "/_kigumi/ui/time.js";

const NAMES = { ...Object.fromEntries(Object.entries(MATCHERS).map(([name, [label]]) => [name, label])), label: "Label" };
const OPS = { "=": "is", "!=": "is not", "=~": "matches", "!~": "does not match" };
const STATE = { active: ["Active", "k-tone-warning"], pending: ["Upcoming", "k-tone-info"] };

// recipientChoice offers Recipient where it can narrow the silence: not
// on one only for the viewer, which covers only what reaches them anyway.
function recipientChoice(select) {
  const scope = $("form").scope.value;
  select.querySelector('option[value="recipient"]').hidden = !ADMIN && scope === "user:";
}

function matcherRow(m = { name: "topic", op: "=", value: "" }) {
  const isLabel = m.name.startsWith("label.");
  const name = el("select", { "aria-label": "Field" }, Object.entries(NAMES).map(([v, l]) => el("option", { value: v }, l)));
  name.value = isLabel ? "label" : m.name;
  const key = el("input", { class: "key", placeholder: "key", "aria-label": "Label key", value: isLabel ? m.name.slice(6) : "", hidden: !isLabel });
  name.addEventListener("change", () => { key.hidden = name.value !== "label"; });
  const op = el("select", { "aria-label": "Operator" }, Object.entries(OPS).map(([v, l]) => el("option", { value: v }, l)));
  op.value = m.op;
  const value = el("input", { class: "value", "aria-label": "Value", value: m.value, required: true });
  // Regular expressions match the whole value; say so where one is asked.
  const hint = () => { value.placeholder = op.value.includes("~") ? "a regular expression, such as token-.*" : ""; };
  op.addEventListener("change", hint);
  hint();
  const row = el("div", { class: "matcher k-small" }, name, key, op, value,
    el("button", { type: "button", class: "secondary", "aria-label": "Remove matcher", onclick: () => row.remove() }, "Remove"));
  recipientChoice(name);
  row.read = () => ({ name: name.value === "label" ? `label.${key.value.trim()}` : name.value, op: op.value, value: value.value });
  return row;
}

let manages = false; // whether an administrator can make them here
let myGroups = []; // the refs of the groups the viewer can silence for

// myGroup is the ref of the viewer's group typed, by name or ref; "" for
// none of theirs.
const myGroup = (typed) => myGroups.find((ref) => ref === typed.trim() || refName(ref) === typed.trim()) ?? "";

// drawScopes offers whose a new silence can be: for an administrator,
// everyone, a group or a person; for anyone else, themselves or one of
// the groups they can silence for, found in the catalog's picker.
function drawScopes(groups) {
  myGroups = groups.filter((g) => g.canSilence).map((g) => g.ref);
  const opts = ADMIN ? [["global:", "Everyone"], ["group:", "A group"], ["user:", "A person"]]
    : [["user:", "Just me"], ...(myGroups.length ? [["group:", "A group of yours"]] : [])];
  $("form").scope.replaceChildren(...opts.map(([v, l]) => el("option", { value: v }, l)));
  // With one group there is nothing to find: it is filled in and kept.
  const f = $("form");
  f.mygroup.closest("kigumi-picker").toggleAttribute("readonly", myGroups.length === 1);
  if (myGroups.length === 1) f.mygroup.value = myGroups[0];
  drawFor(f.scope.value);
}

const HOUR = 3600e3, DAY = 24 * HOUR;
const MAX_DAYS = 90;

let editing = null; // the silence the form changes, null for a new one
let opener = null; // what opened the form, to go back to

// openForm opens the form with matchers: for a new silence, or to change x.
function openForm(matchers, x = null) {
  const f = $("form");
  opener = document.activeElement;
  f.reset();
  editing = x;
  $("matchers").replaceChildren(...(matchers.length ? matchers : [undefined]).map(matcherRow));
  $("form-title").textContent = x ? "Edit silence" : "New silence";
  $("save").textContent = x ? "Save" : "Silence";
  // Whose a silence is stays.
  $("who").hidden = $("who").disabled = Boolean(x);
  $("whose").hidden = !x;
  $("whose").textContent = x ? `For ${!ADMIN && x.scope === "user" ? "you" : whose(x)}. To silence for someone else, make a new one.` : "";
  $("pick-starts").hidden = x?.state === "active";
  $("takeover").hidden = x?.state !== "active";
  if (x) {
    f.comment.value = x.comment;
    f.for.value = "at";
    f.endsAt.value = toInput(new Date(x.endsAt));
    if (x.state === "pending") {
      f.starts.value = "at";
      f.startsAt.value = toInput(new Date(x.startsAt));
    }
  } else if (myGroups.length === 1) {
    // The picker puts back its first value after a reset, a tick later.
    setTimeout(() => { f.mygroup.value = myGroups[0]; });
  }
  drawFor(x ? `${x.scope}:` : f.scope.value);
  drawTimes();
  $("new").hidden = false;
  $("open-new").hidden = true;
  f.comment.focus();
}

// openAgain opens the form for a new silence like the past one x.
function openAgain(x) {
  openForm(x.matchers);
  const f = $("form");
  f.scope.value = `${x.scope}:`;
  drawFor(f.scope.value);
  const owner = ADMIN ? f[x.scope] : x.scope === "group" ? f.mygroup : null;
  // After the reset has emptied the pickers.
  if (owner) setTimeout(() => { owner.value = x.owner; });
  f.comment.value = x.comment;
}

// mayAgain reports whether the form can make one like x here.
const mayAgain = (x) => ADMIN ? manages : x.scope === "user" || (x.scope === "group" && myGroups.includes(x.owner));

function closeForm() {
  $("new").hidden = true;
  $("open-new").hidden = false;
  editing = null;
  history.replaceState(null, "", location.pathname);
  (opener?.isConnected && opener !== document.body ? opener : $("open-new")).focus();
}

// drawFor shows the fields that say whose a silence with scope is.
function drawFor(scope) {
  const f = $("form");
  $("matchers").querySelectorAll('select[aria-label="Field"]').forEach(recipientChoice);
  // An administrator's group or person silence names whom.
  for (const [kind, id] of [["group", "pick-group"], ["user", "pick-user"]]) {
    const on = ADMIN && scope === `${kind}:`;
    $(id).hidden = !on;
    f[kind].required = on;
  }
  // Anyone else's group silence names one of their groups.
  const mine = !ADMIN && scope === "group:";
  $("pick-mine").hidden = !mine;
  f.mygroup.required = mine;
  $("note").hidden = !scope.startsWith("global:");
  $("note").textContent = "A silence for everyone holds back required topics too, such as a leaked token. It is logged.";
}

// drawTimes shows a date and time where one is chosen.
function drawTimes() {
  const f = $("form");
  for (const [choice, input] of [[f.starts, f.startsAt], [f.for, f.endsAt]]) {
    const on = choice.value === "at";
    input.hidden = !on;
    input.required = on;
    input.setCustomValidity("");
    if (on && !input.value) input.value = toInput(new Date(Date.now() + (input === f.startsAt ? HOUR : DAY)));
  }
  $("zone").hidden = f.starts.value !== "at" && f.for.value !== "at";
  $("zone").textContent = `Times are in ${timeZone} (${zoneName()}).`;
}

// moment is the time in input; was, the exact one it was filled from,
// while it is untouched: the input has no seconds.
const moment = (input, was) => was && toInput(new Date(was)) === input.value ? new Date(was) : fromInput(input.value);

// times answers when the silence in the form starts (null for now) and
// ends, or null once it has said what is wrong with them.
function times() {
  const f = $("form");
  const now = Date.now();
  const starts = f.starts.value === "at" ? moment(f.startsAt, editing?.startsAt) : null;
  const from = Math.max(now, starts?.getTime() ?? 0);
  const ends = f.for.value === "at" ? moment(f.endsAt, editing?.endsAt) : new Date(from + Number(f.for.value) * HOUR);
  const wrong = !ends ? "Pick a date and time." : ends.getTime() <= now ? "Pick a time in the future."
    : ends.getTime() <= from ? "Pick a time after the start." : ends.getTime() - from > MAX_DAYS * DAY ? `A silence lasts at most ${MAX_DAYS} days.` : "";
  if (!wrong) return { starts, ends };
  f.endsAt.setCustomValidity(wrong);
  f.endsAt.reportValidity();
  return null;
}

$("form").addEventListener("change", (e) => {
  if (e.target.name === "scope") drawFor(e.target.value);
  if (e.target.name === "starts" || e.target.name === "for") drawTimes();
});
// What was wrong with the times may be right now.
$("form").addEventListener("input", () => $("form").endsAt.setCustomValidity(""));

// A group typed must be one of the viewer's.
$("form").mygroup.addEventListener("input", (e) => {
  e.target.setCustomValidity(e.target.value.trim() && !myGroup(e.target.value) ? "Pick one of your groups." : "");
});

$("form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = e.target;
  const when = times();
  if (!when) return;
  const body = {
    matchers: [...$("matchers").children].map((r) => r.read()),
    startsAt: when.starts?.toISOString(),
    endsAt: when.ends.toISOString(),
    comment: f.comment.value,
  };
  try {
    if (editing) {
      if (editing.state === "pending" && !body.startsAt) body.startsAt = new Date().toISOString();
      await api(`/silences/${encodeURIComponent(editing.id)}`, { method: "PUT", body: JSON.stringify({ ...body, revision: editing.revision }) });
      shell.notify("Saved.");
    } else {
      const scope = f.scope.value.replace(/:$/, "");
      const owner = ADMIN ? (scope !== "global" ? f[scope].value.trim() : "") : scope === "group" ? myGroup(f.mygroup.value) : "";
      await api("/silences", { method: "POST", body: JSON.stringify({ scope, owner: owner || undefined, ...body }) });
      shell.notify("Silenced.");
    }
    closeForm();
    load();
  } catch (err) {
    shell.notify(err.message, "error");
  }
});

async function end(x) {
  const ok = await shell.confirm({ title: "End this silence?", message: "Matching notifications will reach people again.", confirm: "End silence", tone: "danger" });
  if (!ok) return;
  try {
    await api(`/silences/${encodeURIComponent(x.id)}`, { method: "DELETE" });
    load();
  } catch (err) {
    shell.notify(err.message, "error");
  }
}

// whose is who x is for, in full: another namespace may have the same name.
const whose = (x) => x.scope === "global" ? "everyone" : `${refName(x.owner)} (${x.owner})`;
const whoseCell = (x) => el("td", {}, x.scope === "global" ? "Everyone"
  : [el("a", { href: catalogHref(x.owner) }, refName(x.owner)), el("div", { class: "k-meta" }, x.owner)]);
const matchesCell = (x) => el("td", {}, el("div", { class: "chips" }, x.matchers.map((m) => el("span", { class: "chip" }, `${m.name} ${m.op} ${m.value}`))));
const button = (label, onclick) => el("button", { type: "button", class: "secondary", onclick }, label);

function row(x) {
  const [label, tone] = STATE[x.state] ?? [x.state, ""];
  return el("tr", {},
    el("td", {}, el("span", { class: `k-badge ${tone}` }, label)),
    whoseCell(x), matchesCell(x),
    el("td", { class: "until" }, x.state === "pending" ? ["Starts ", time(x.startsAt), el("br"), "Ends "] : null, time(x.endsAt)),
    el("td", {}, x.comment, el("div", { class: "k-meta" }, `by ${refName(x.createdBy)}`, x.changedBy ? `, changed by ${refName(x.changedBy)}` : "")),
    el("td", { class: "k-actions" }, x.canEnd ? [button("Edit", () => openForm(x.matchers, x)), " ", button("End", () => end(x))] : null));
}

function pastRow(x) {
  const ended = x.replacedBy ? `, changed by ${refName(x.endedBy)}` : x.endedBy ? `, ended by ${refName(x.endedBy)}` : "";
  return el("tr", {}, whoseCell(x), matchesCell(x), el("td", {}, time(x.endsAt)),
    el("td", {}, x.comment, el("div", { class: "k-meta" }, `by ${refName(x.createdBy)}`, ended)),
    el("td", { class: "k-actions" }, mayAgain(x) ? button("Silence again", () => openAgain(x)) : null));
}

const list = (query) => api(`/silences?${new URLSearchParams({ ...(ADMIN ? { scope: "all" } : {}), ...query })}`);

let past = { page: 1, size: 25 }; // the page of past silences shown

async function loadPast(page = past.page, size = past.size) {
  const answer = await list({ state: "expired", limit: size, offset: (page - 1) * size });
  const pages = Math.max(1, Math.ceil(answer.total / size));
  if (page > pages) return loadPast(pages, size); // some are forgotten since
  past = { page, size };
  $("past").hidden = answer.total === 0;
  $("past-count").textContent = String(answer.total);
  $("past-list").replaceChildren(...answer.items.map(pastRow));
  const go = (p, n) => loadPast(p, n).catch(failed);
  $("past-pager").replaceChildren(answer.total <= 25 ? "" : pager({
    page, pages, start: (page - 1) * size, count: answer.items.length, total: answer.total, size, label: "Pages of past silences",
    on: { page: (p) => go(p, size), size: (n) => go(1, n) },
  }));
}

const failed = (err) => shell.notify(`Couldn't load silences: ${err.message}`, "error");

async function load() {
  try {
    const [s, g] = await Promise.all([list({ state: "current" }), ADMIN ? { items: [] } : api("/groups")]);
    const order = { active: 0, pending: 1 };
    const items = s.items.sort((a, b) => order[a.state] - order[b.state] || b.createdAt.localeCompare(a.createdAt));
    $("list").replaceChildren(...items.map(row));
    $("empty").hidden = items.length > 0;
    if (!$("form").scope.options.length) drawScopes(g.items);
    await loadPast();
  } catch (err) {
    failed(err);
  }
}

$("add").addEventListener("click", () => $("matchers").append(matcherRow()));
$("open-new").addEventListener("click", () => openForm([]));
$("cancel").addEventListener("click", closeForm);

tabs(ADMIN ? "admin/silences/" : "silences/");
// Reading everyone's silences alone makes none.
manages = ADMIN && (await access()).silences.manage;
if (ADMIN && !manages) $("open-new").hidden = true;
await load();
// Opened from a notification: a matcher for each thing the address names.
const q = new URLSearchParams(location.search);
const from = [...q].filter(([k]) => k in NAMES || k.startsWith("label.")).map(([name, value]) => ({ name, op: "=", value }));
if (from.length) openForm(from);
