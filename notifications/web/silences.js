// The silences page: the silences the viewer may see, to end theirs, and a
// form for a new one, filled from the address ("Silence" on a notification
// opens it with that sender, topic and labels).
import { $, api, el, isManager, refName, shell, tabs, time } from "./common.js";

const NAMES = { plugin: "Plugin", topic: "Topic", severity: "Severity", channel: "Channel", recipient: "Recipient", group: "Through group", label: "Label" };
const OPS = { "=": "is", "!=": "is not", "=~": "matches", "!~": "does not match" };
const STATE = { active: ["Active", "k-tone-warning"], pending: ["Starts later", "k-tone-info"], expired: ["Ended", ""] };

function matcherRow(m = { name: "topic", op: "=", value: "" }) {
  const isLabel = m.name.startsWith("label.");
  const name = el("select", { "aria-label": "Field" }, Object.entries(NAMES).map(([v, l]) => el("option", { value: v }, l)));
  name.value = isLabel ? "label" : m.name;
  const key = el("input", { class: "key", placeholder: "key", "aria-label": "Label key", value: isLabel ? m.name.slice(6) : "", hidden: !isLabel });
  name.addEventListener("change", () => { key.hidden = name.value !== "label"; });
  const op = el("select", { "aria-label": "Operator" }, Object.entries(OPS).map(([v, l]) => el("option", { value: v }, l)));
  op.value = m.op;
  const value = el("input", { class: "value", "aria-label": "Value", value: m.value, required: true });
  const row = el("div", { class: "matcher" }, name, key, op, value,
    el("button", { type: "button", class: "secondary", "aria-label": "Remove matcher", onclick: () => row.remove() }, "Remove"));
  row.read = () => ({ name: name.value === "label" ? `label.${key.value.trim()}` : name.value, op: op.value, value: value.value });
  return row;
}

async function drawScopes(groups) {
  const opts = [["user:", "Just me"], ...groups.filter((g) => g.mayEdit).map((g) => [`group:${g.ref}`, `Group ${refName(g.ref)}`])];
  if (await isManager()) opts.push(["global:", "Everyone"]);
  $("form").scope.replaceChildren(...opts.map(([v, l]) => el("option", { value: v }, l)));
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
  history.replaceState(null, "", location.pathname);
}

$("form").addEventListener("change", (e) => {
  if (e.target.name === "scope") {
    $("note").hidden = !e.target.value.startsWith("global:");
    $("note").textContent = "A silence for everyone holds back required topics too, such as a leaked token. It is logged.";
  }
});

$("form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = e.target;
  const [scope, owner] = f.scope.value.split(/:(.*)/s);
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
    el("td", {}, x.comment, el("div", { class: "sub k-muted" }, `by ${refName(x.createdBy)}`, x.endedBy ? `, ended by ${refName(x.endedBy)}` : "")),
    el("td", { class: "k-actions" }, x.mayEnd ? el("button", { type: "button", class: "secondary", onclick: () => end(x) }, "End") : null));
}

async function load() {
  try {
    const [s, g] = await Promise.all([api("/silences"), api("/groups")]);
    const order = { active: 0, pending: 1, expired: 2 };
    const items = s.items.sort((a, b) => order[a.state] - order[b.state] || b.createdAt.localeCompare(a.createdAt));
    $("list").replaceChildren(...items.map(row));
    $("empty").hidden = items.length > 0;
    if (!$("form").scope.options.length) await drawScopes(g.items);
  } catch (err) {
    shell.notify(`Silences are unavailable (${err.message}).`, "error");
  }
}

$("add").addEventListener("click", () => $("matchers").append(matcherRow()));
$("open-new").addEventListener("click", () => openForm([]));
$("cancel").addEventListener("click", closeForm);

tabs("silences/");
await load();
// Opened from a notification: a matcher for each thing the address names.
const q = new URLSearchParams(location.search);
const from = [...q].filter(([k]) => k in NAMES || k.startsWith("label.")).map(([name, value]) => ({ name, op: "=", value }));
if (from.length) openForm(from);
