// The settings page: the viewer's choices per topic and per group, and
// the settings of the groups they are in; under /admin/, only the settings
// of every group with some, and of any group found.
import { $, ADMIN, access, api, el, refName, shell, tabs, time } from "./common.js";

const SEVERITY = { info: "Info", warning: "Warning", danger: "Danger" };

let topics = []; // as GET /preferences answers them
let saved = {}; // the viewer's choices, as stored
let emailChannel = false;
let emailDefault = false; // the plugin's personalEmail
let channels = [];
let groups = []; // as GET /groups answers them
let defaults = {}; // a group's settings until it has its own

const prune = (o) => Object.fromEntries(Object.entries(o).filter(([, v]) => v != null && (typeof v !== "object" || Object.keys(v).length)));

async function savePrefs() {
  saved.topics = prune(Object.fromEntries(Object.entries(saved.topics ?? {}).map(([k, v]) => [k, prune(v)])));
  saved.groups = prune(Object.fromEntries(Object.entries(saved.groups ?? {}).map(([k, v]) => [k, prune({ ...v, topics: prune(v.topics ?? {}) })])));
  try {
    saved = await api("/preferences", { method: "PUT", body: JSON.stringify(saved) });
    shell.notify("Saved.");
  } catch (err) {
    shell.notify(err.message, "error");
  }
  await load();
}

function setTopic(key, field, on, dflt) {
  saved.topics ??= {};
  const t = (saved.topics[key] ??= {});
  t[field] = on === dflt ? null : on;
  savePrefs();
}

function topicCell(t, field) {
  const box = el("input", { type: "checkbox", checked: t[field], disabled: t.required,
    "aria-label": `${t.title || t.key}: ${field}`,
    onchange: (e) => setTopic(t.key, field, e.target.checked, field === "inbox" || emailDefault) });
  return el("td", { class: "check" }, box);
}

function drawTopics() {
  $("email-head").hidden = !emailChannel;
  $("no-email").hidden = emailChannel;
  $("topics").replaceChildren(...topics.map((t) => el("tr", {},
    el("td", {},
      el("div", { class: "topic-title" }, t.title || t.id, " ", t.required ? el("span", { class: "k-badge k-tone-warning" }, "Required") : null),
      el("div", { class: "topic-desc k-muted" }, [t.description, t.plugin].filter(Boolean).join(" · "))),
    topicCell(t, "inbox"),
    emailChannel ? topicCell(t, "email") : null)));
}

// drawMine draws the viewer's inbox choice for each of their groups.
function drawMine(groups) {
  const refs = Object.keys(groups).sort();
  $("mine").hidden = refs.length === 0;
  $("my-groups").replaceChildren(...refs.map((ref) => {
    const g = groups[ref] ?? {};
    const set = (f) => {
      saved.groups ??= {};
      f((saved.groups[ref] ??= {}));
      savePrefs();
    };
    const optional = topics.filter((t) => !t.required);
    return el("article", { class: "k-card group" },
      el("h3", {}, refName(ref)),
      el("label", { class: "inline" },
        el("input", { type: "checkbox", checked: g.inbox !== false,
          onchange: (e) => set((p) => { p.inbox = e.target.checked ? null : false; }) }),
        "Inbox copies of what is sent to this group"),
      optional.length ? el("details", { class: "per-topic" },
        el("summary", {}, `Per topic${Object.keys(g.topics ?? {}).length ? ` (${Object.keys(g.topics).length} set)` : ""}`),
        el("div", { class: "rows" }, optional.flatMap((t) => {
          const v = g.topics?.[t.key];
          const sel = el("select", { "aria-label": `${t.title}: from ${refName(ref)}`,
            onchange: (e) => set((p) => { p.topics ??= {}; p.topics[t.key] = e.target.value === "" ? null : e.target.value === "on"; }) },
          el("option", { value: "" }, "As above"), el("option", { value: "on" }, "On"), el("option", { value: "off" }, "Off"));
          sel.value = v == null ? "" : v ? "on" : "off";
          return [el("span", {}, t.title || t.id), sel];
        }))) : null);
  }));
}

function check(name, label, on, disabled, value) {
  return el("label", {}, el("input", { type: "checkbox", name, checked: on, disabled, value }), label);
}

// drawGroups draws each group's settings, to change where the viewer may.
function drawGroups(items) {
  $("group-settings").hidden = !ADMIN && items.length === 0;
  const destinations = channels.flatMap((c) => (c.destinations ?? []).map((d) => [`${c.id}/${d.name}`, `${c.title || c.id}: ${d.title || d.name}`]));
  if (ADMIN && items.length === 0) {
    const d = defaults;
    const where = ["members' inboxes", d.email ? "the group's email" : null].filter(Boolean).join(" and ");
    $("groups").replaceChildren(el("p", { class: "k-muted" }, `No group has chosen its own settings, so every group has the defaults: ${SEVERITY[d.minSeverity] ?? d.minSeverity} and above, to ${d.inbox ? where : "no inbox"}.`));
    return;
  }
  $("groups").replaceChildren(...items.map(({ ref, settings: s, mayEdit }) => {
    const off = !mayEdit;
    const sev = el("select", { name: "minSeverity", disabled: off }, Object.entries(SEVERITY).map(([v, l]) => el("option", { value: v }, `${l} and above`)));
    sev.value = s.minSeverity;
    const form = el("form", { onsubmit: (e) => saveGroup(e, ref) },
      el("fieldset", {}, el("legend", {}, "Members' inboxes"), el("div", { class: "choices" }, check("inbox", "Each member gets it in their inbox", s.inbox, off))),
      el("label", {}, "Takes", " ", sev),
      el("fieldset", {}, el("legend", {}, "Topics it takes (none chosen: all)"),
        el("div", { class: "choices" }, topics.filter((t) => !t.required).map((t) => check("topic", t.title || t.key, s.topics.includes(t.key), off, t.key)))),
      emailChannel ? el("fieldset", {}, el("legend", {}, "Email"), el("div", { class: "choices" }, check("email", "Once to the group's own address (its profile.email)", s.email, off))) : null,
      destinations.length || s.destinations.length ? el("fieldset", {}, el("legend", {}, "Destinations"),
        el("div", { class: "choices" }, [...new Map([...destinations, ...s.destinations.map((d) => [d, `${d} (gone)`])]).entries()]
          .map(([v, l]) => check("destination", l, s.destinations.includes(v), off, v)))) : null,
      el("div", { class: "foot" },
        mayEdit ? el("button", { type: "submit" }, "Save") : el("span", { class: "k-muted" }, "You may not change this group's settings."),
        s.updatedBy ? el("span", { class: "k-muted" }, `Changed by ${refName(s.updatedBy)} `, time(s.updatedAt)) : null));
    return el("article", { class: "k-card group" }, el("h3", {}, refName(ref)), form);
  }));
}

async function saveGroup(e, ref) {
  e.preventDefault();
  const f = e.target;
  const values = (name) => [...f.querySelectorAll(`input[name="${name}"]:checked`)].map((b) => b.value);
  const body = { inbox: f.inbox.checked, minSeverity: f.minSeverity.value, topics: values("topic"), email: !!f.email?.checked, destinations: values("destination") };
  try {
    await api(`/groups/${ref.replace(/^group:/, "")}`, { method: "PUT", body: JSON.stringify(body) });
    shell.notify("Saved.");
  } catch (err) {
    shell.notify(err.message, "error");
  }
  await load();
}

async function load() {
  try {
    const [p, g, c] = await Promise.all([api("/preferences"), api(ADMIN ? "/groups?scope=all" : "/groups"), api("/channels")]);
    topics = p.topics;
    saved = p.saved ?? {};
    emailChannel = p.email;
    emailDefault = p.emailDefault;
    channels = c.items;
    groups = g.items;
    defaults = g.defaults;
    if (!ADMIN) {
      drawTopics();
      drawMine(p.groups);
    }
    drawGroups(groups);
  } catch (err) {
    shell.notify(`Settings are unavailable (${err.message}).`, "error");
  }
}

if (ADMIN) {
  $("my-topics").hidden = true;
  // Finding a group is for changing it.
  access().then((a) => { $("find").hidden = !a.groups.manage; });
  $("group-settings").querySelector("p").textContent = "Each group's settings. Groups that have not chosen have the defaults; find one to change its settings. Required topics reach every channel whatever a group takes.";
  // A group found that has no settings yet gets a card with the defaults.
  $("find").addEventListener("kigumi:pick", (e) => {
    const ref = e.detail.value;
    if (!ref.startsWith("group:")) return;
    if (!groups.some((g) => g.ref === ref)) groups = [{ ref, settings: { topics: [], destinations: [], ...defaults }, mayEdit: true }, ...groups];
    drawGroups(groups);
    $("find").reset();
  });
  $("find").addEventListener("submit", (e) => e.preventDefault());
}
tabs(ADMIN ? "admin/groups/" : "settings/");
load();
