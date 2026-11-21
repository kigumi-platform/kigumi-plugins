// The silences page: the viewer's silences, their groups' and the global
// ones, to end theirs, and a form for a new one, filled from the address
// ("Silence" on a notification opens it with that sender, topic and
// labels). Under /admin/, everyone's, and new ones for everyone.
import { $, ADMIN, MATCHERS, access, api, el, refName, shell, tabs, time } from "./common.js";

const NAMES = { ...Object.fromEntries(Object.entries(MATCHERS).map(([name, [label]]) => [name, label])), label: "Label" };
const OPS = { "=": "is", "!=": "is not", "=~": "matches", "!~": "does not match" };
const STATE = { active: ["Active", "k-tone-warning"], pending: ["Starts later", "k-tone-info"], expired: ["Ended", ""] };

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
  f.scope.dispatchEvent(new Event("change", { bubbles: true }));
}

function openForm(matchers) {
  $("matchers").replaceChildren(...(matchers.length ? matchers : [undefined]).map(matcherRow));
  $("new").hidden = false;
  $("open-new").hidden = true;
  $("form").comment.focus();
}

function closeForm() {
  $("new").hidden = true;
  $("open-new").hidden = false;
  $("form").reset();
  // The picker puts back its first value after a reset, a tick later.
  if (myGroups.length === 1) setTimeout(() => { $("form").mygroup.value = myGroups[0]; });
  history.replaceState(null, "", location.pathname);
}

$("form").addEventListener("change", (e) => {
  const f = $("form");
  if (e.target.name === "scope") {
    $("matchers").querySelectorAll('select[aria-label="Field"]').forEach(recipientChoice);
    // An administrator's group or person silence names whom.
    for (const [kind, id] of [["group", "pick-group"], ["user", "pick-user"]]) {
      const on = ADMIN && e.target.value === `${kind}:`;
      $(id).hidden = !on;
      f[kind].required = on;
    }
    // Anyone else's group silence names one of their groups.
    const mine = !ADMIN && e.target.value === "group:";
    $("pick-mine").hidden = !mine;
    f.mygroup.required = mine;
    $("note").hidden = !e.target.value.startsWith("global:");
    $("note").textContent = "A silence for everyone holds back required topics too, such as a leaked token. It is logged.";
  }
});

// A group typed must be one of the viewer's.
$("form").mygroup.addEventListener("input", (e) => {
  e.target.setCustomValidity(e.target.value.trim() && !myGroup(e.target.value) ? "Pick one of your groups." : "");
});

$("form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = e.target;
  const scope = f.scope.value.replace(/:$/, "");
  const owner = ADMIN ? (scope !== "global" ? f[scope].value.trim() : "") : scope === "group" ? myGroup(f.mygroup.value) : "";
  const body = {
    scope, owner: owner || undefined,
    matchers: [...$("matchers").children].map((r) => r.read()),
    endsAt: new Date(Date.now() + Number(f.for.value) * 3600e3).toISOString(),
    comment: f.comment.value,
  };
  try {
    await api("/silences", { method: "POST", body: JSON.stringify(body) });
    shell.notify("Silenced.");
    closeForm();
    load();
  } catch (err) {
    shell.notify(err.message, "error");
  }
});

async function end(x) {
  const ok = await shell.confirm({ title: "End this silence?", message: "What it matches reaches people again from now on.", confirm: "End silence", tone: "danger" });
  if (!ok) return;
  try {
    await api(`/silences/${encodeURIComponent(x.id)}`, { method: "DELETE" });
    load();
  } catch (err) {
    shell.notify(err.message, "error");
  }
}

function row(x) {
  const [label, tone] = STATE[x.state] ?? [x.state, ""];
  const scope = x.scope === "global" ? "Everyone" : x.scope === "group" ? `Group ${refName(x.owner)}` : refName(x.owner);
  return el("tr", { class: x.state },
    el("td", {}, el("span", { class: `k-badge ${tone}` }, label)),
    el("td", {}, scope),
    el("td", {}, el("div", { class: "chips" }, x.matchers.map((m) => el("span", { class: "chip" }, `${m.name} ${m.op} ${m.value}`)))),
    el("td", {}, x.state === "pending" ? ["from ", time(x.startsAt), el("br"), "to "] : null, time(x.endsAt)),
    el("td", {}, x.comment, el("div", { class: "k-meta" }, `by ${refName(x.createdBy)}`, x.endedBy ? `, ended by ${refName(x.endedBy)}` : "")),
    el("td", { class: "k-actions" }, x.canEnd ? el("button", { type: "button", class: "secondary", onclick: () => end(x) }, "End") : null));
}

async function load() {
  try {
    const [s, g] = await Promise.all([api(ADMIN ? "/silences?scope=all" : "/silences"), ADMIN ? { items: [] } : api("/groups")]);
    const order = { active: 0, pending: 1, expired: 2 };
    const items = s.items.sort((a, b) => order[a.state] - order[b.state] || b.createdAt.localeCompare(a.createdAt));
    $("list").replaceChildren(...items.map(row));
    $("empty").hidden = items.length > 0;
    if (!$("form").scope.options.length) drawScopes(g.items);
  } catch (err) {
    shell.notify(`Silences are unavailable (${err.message}).`, "error");
  }
}

$("add").addEventListener("click", () => $("matchers").append(matcherRow()));
$("open-new").addEventListener("click", () => openForm([]));
$("cancel").addEventListener("click", closeForm);

tabs(ADMIN ? "admin/silences/" : "silences/");
// Reading everyone's silences alone makes none.
if (ADMIN && !(await access()).silences.manage) $("open-new").hidden = true;
await load();
// Opened from a notification: a matcher for each thing the address names.
const q = new URLSearchParams(location.search);
const from = [...q].filter(([k]) => k in NAMES || k.startsWith("label.")).map(([name, value]) => ({ name, op: "=", value }));
if (from.length) openForm(from);
