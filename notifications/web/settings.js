// The settings page: the viewer's choices per topic and per group, and
// how the groups they are in are routed; under /admin/, only every group's
// NotificationPolicy. Routing is catalog code, so it is only shown here.
import { $, ADMIN, api, catalogHref, el, refName, shell, tabs } from "./common.js";

const SEVERITY = { info: "Info", warning: "Warning", danger: "Danger" };

let topics = []; // as GET /preferences answers them
let saved = {}; // the viewer's choices, as stored
let emailChannel = false;
let emailDefault = false; // the plugin's personalEmail
let channels = [];
let groups = []; // as GET /groups answers them
let defaults = {}; // the routing of groups without a policy
let complete = true; // whether the catalog had read every source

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
  
  
  const severityText = (min) => (min && min !== "info" ? `${SEVERITY[min] ?? min} and above` : null);
  
  // filterText says what a policy's or a route's filter lets through.
  function filterText(f, all = "Always") {
    const parts = [severityText(f.minSeverity), f.topics?.length ? f.topics.map((k) => topics.find((t) => t.key === k)?.title || k).join(", ") : null,
      ...(f.match ?? []).map((m) => `${m.name} ${m.op} ${m.value}`)].filter(Boolean);
    return parts.length ? parts.join(" · ") : all;
  }
  
  // routeTarget is where a route goes: the channel's title, the
  // destination's, linked to the entity that declares it, and its name. A
  // destination without a namespace is in the policy's, as the hub has it.
  function routeTarget(to, item) {
    if (to === "email") {
      return item.email
        ? { channel: "Email", title: item.email, href: `mailto:${item.email}`, name: "profile.email" }
        : { channel: "Email", title: "The group's address", name: "none in the catalog (profile.email)" };
    }
    const [id, ...rest] = to.split("/");
    const c = channels.find((ch) => ch.id === id);
    const name = rest.join("/");
    const ns = (item.policy.ref || item.ref).split(":")[1].split("/")[0];
    const d = c?.destinations?.find((x) => x.name === name) ?? c?.destinations?.find((x) => x.name === `${ns}/${name}`);
    return { channel: c?.title || id, title: d?.title || name, href: d?.source ? catalogHref(d.source) : null, name: d?.title ? name : null };
  }
  
  // scheduleLinks are schedules, each linked to its catalog page.
  const scheduleLinks = (refs) => refs.flatMap((ref, i) => [i ? ", " : null, el("a", { href: catalogHref(ref) }, refName(ref))]);

  // nowBadge says whether something applies now.
  const nowBadge = (text, on) => el("span", { class: `k-badge now ${on ? "k-tone-ok" : ""}` }, text);

  // ROUTE_NOW is what a route does now, as the hub says; a value not
  // known here is sending. MUTE_NOW is whether a mute holds back now; a
  // value not known here is idle.
  const ROUTE_NOW = { "": ["Sending now", true], sending: ["Sending now", true], inactive: ["Not active now", false], muted: ["Muted now", false], unknown: ["Not known yet", false] };
  const MUTE_NOW = { "": ["Not now", false], muting: ["Muting now", true], idle: ["Not now", false], unknown: ["Not known yet", false] };

  // routesTable draws a policy's routes. They have no order: every one
  // that matches, and is active, sends.
  function routesTable(item) {
    return el("table", { class: "routes" },
      el("thead", {}, el("tr", {}, el("th", {}, "Channel"), el("th", {}, "Destination"), el("th", {}, "When"))),
      el("tbody", {}, item.policy.routes.map((r) => {
        const t = routeTarget(r.to, item);
        return el("tr", {}, el("td", {}, t.channel),
          el("td", {}, t.href ? el("a", { href: t.href }, t.title) : t.title, t.name ? el("div", { class: "k-muted sub" }, t.name) : null),
          el("td", {}, filterText(r),
            r.activeDuring?.length ? el("div", { class: "sub" }, "during ", scheduleLinks(r.activeDuring)) : null,
            r.mutedDuring?.length ? el("div", { class: "sub" }, "muted during ", scheduleLinks(r.mutedDuring)) : null,
            r.activeDuring?.length || r.mutedDuring?.length ? el("div", { class: "sub" }, nowBadge(...(ROUTE_NOW[r.now] ?? ROUTE_NOW[""]))) : null));
      })));
  }

  // muteTable draws a policy's mutes: what each holds back, while which
  // schedules, and why.
  function muteTable(p) {
    return el("table", { class: "routes mutes" },
      el("thead", {}, el("tr", {}, el("th", {}, "Muted during"), el("th", {}, "What"), el("th", {}, "Why"))),
      el("tbody", {}, p.mute.map((m) => el("tr", {},
        el("td", {}, scheduleLinks(m.during), " ", nowBadge(...(MUTE_NOW[m.now] ?? MUTE_NOW[""]))),
        el("td", {}, filterText(m, "Everything but required topics")),
        el("td", {}, m.comment)))));
  }
  
  // drawGroups draws how each group is routed. Routing is code, a
  // NotificationPolicy in the catalog, so it is shown here, not changed.
  function drawGroups(items) {
    $("group-settings").hidden = !ADMIN && items.length === 0;
    const d = defaults;
    const dflt = `${d.inbox ? "members' inboxes" : "no inboxes"}${d.email ? " and the group's email" : ""}, ${severityText(d.minSeverity) ?? "every severity"}`;
    const shown = ADMIN ? items.filter((g) => g.policy.ref) : items;
    const note = [
      complete ? null : el("p", { class: "k-tone-warning" }, "The catalog has not read every source yet, such as just after kigumi starts: a group may show the defaults until its policy is read, and schedules may not be known."),
      el("p", { class: "k-muted" }, `A group without a NotificationPolicy has the defaults: ${dflt}.`),
    ].filter(Boolean);
    if (shown.length === 0) {
      $("groups").replaceChildren(...note, el("p", { class: "k-muted" }, "No group has a NotificationPolicy you may read."));
      return;
    }
    $("groups").replaceChildren(...note, ...shown.map((item) => {
      const { ref, policy: p } = item;
      return el("article", { class: "k-card group" },
      el("h3", {}, refName(ref), p.ref
        ? el("a", { class: "source", href: catalogHref(p.ref) }, `Policy ${refName(p.ref)}`)
        : el("span", { class: "k-badge" }, "Defaults")),
      p.problems?.length ? el("ul", { class: "problems" }, p.problems.map((x) => el("li", { class: "k-tone-danger" }, x))) : null,
      el("dl", {},
        el("dt", {}, "Inboxes"), el("dd", {}, p.inbox ? "Each member gets it" : "Off"),
        el("dt", {}, "Receives"), el("dd", {}, filterText(p, "All notifications")),
        p.routes.length ? null : [el("dt", {}, "Routes"), el("dd", {}, "None")]),
      p.routes.length ? routesTable(item) : null,
      p.mute?.length ? muteTable(p) : null);
  }));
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
    complete = g.complete;
    if (!ADMIN) {
      $("popups").value = saved.popups ?? "urgent";
      drawTopics();
      drawMine(p.groups);
    }
    drawGroups(groups);
  } catch (err) {
    shell.notify(`Settings are unavailable (${err.message}).`, "error");
  }
}

// Urgent is the default, so it is kept as no choice.
$("popups").addEventListener("change", (e) => {
  saved.popups = e.target.value === "urgent" ? null : e.target.value;
  savePrefs();
});

// Desktop notifications are this browser's, so the shell keeps them, not
// the preferences; a shell without them shows nothing.
const DESKTOP_TEXT = {
  on: "On in this browser: what would pop up shows on the desktop instead while kigumi is open but not in front, such as behind another app.",
  off: "What would pop up can show on the desktop instead while kigumi is open but not in front, such as behind another app. Turned on per browser.",
  denied: "This browser blocks kigumi's notifications; allow them in its site settings to turn them on here.",
};
const desktop = shell.desktopNotifications;
function drawDesktop(state) {
  const text = DESKTOP_TEXT[state];
  $("desktop").hidden = !text;
  if (!text) return;
  $("desktop-text").textContent = text;
  const toggle = $("desktop-toggle");
  toggle.hidden = state === "denied";
  toggle.textContent = state === "on" ? "Turn off" : "Turn on";
}
if (desktop && !ADMIN) {
  drawDesktop(desktop.state);
  $("desktop-toggle").addEventListener("click", async () => {
    drawDesktop(desktop.state === "on" ? desktop.disable() : await desktop.enable());
  });
  // The browser's permission can change in its site settings while the
  // page is open.
  const redraw = () => drawDesktop(desktop.state);
  document.addEventListener("visibilitychange", redraw);
  navigator.permissions?.query({ name: "notifications" }).then((p) => p.addEventListener("change", redraw), () => {});
}

if (ADMIN) {
  $("my-popups").hidden = true;
  $("my-topics").hidden = true;
  $("group-settings").querySelector("h2").textContent = "Group routing";
  $("group-settings").querySelector("p").textContent = "Every group's NotificationPolicy you may read in the catalog, and what is wrong with each. Policies are changed where the catalog's source is.";
}
tabs(ADMIN ? "admin/groups/" : "settings/");
load();
