// A workflow's form, one page at a time, then a review, then the started run,
// on the Workflows page or in a dialog over an entity's page. The server
// checks everything again.

import { formatter, formatterIn, fromInput, timeZone, toInput, unwall, wall, zoneName } from "/_kigumi/ui/time.js";
import { Cursors, pager } from "/_kigumi/ui/pager.js";

export function el(tag, props = {}, ...children) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else if (k in n && k !== "list") n[k] = v;
    else n.setAttribute(k, v === true ? "" : v);
  }
  n.append(...children.filter((c) => c !== null && c !== undefined));
  return n;
}

export const banner = (text, tone) => el("p", { className: `k-banner${tone ? ` k-tone-${tone}` : ""}`, role: "alert" }, text);

// runLink is the link to run: in a new tab when it leaves the site.
export function runLink(run, props = {}) {
  return el("a", { href: run.href, target: run.external ? "_blank" : null, rel: run.external ? "noopener" : null, ...props },
    run.external ? "View the run (opens in a new tab)" : "View the run");
}

const label = (f) => f.title || f.name;
const sentence = (s) => `${s[0].toUpperCase()}${s.slice(1)}.`;

// text is how a value reads on the review page: an entity or picker field's
// values by the labels of what was picked, when known.
function text(f, v, titles) {
  if (f.type === "boolean") return v ? "Yes" : "No";
  if ((f.entity || f.picker) && v) {
    return String(v).split(",").map((ref) => (titles.get(ref) ? `${titles.get(ref)} (${ref})` : ref)).join(", ");
  }
  return v === undefined || v === "" ? "Not set" : String(v);
}

function runId() {
  const b = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

function input(f, value) {
  const id = `f-${f.name}`;
  const common = { id, name: f.name, required: !!f.required && f.type !== "boolean" };
  if (f.enum?.length) {
    const select = el("select", common, f.required ? null : el("option", { value: "" }, "Not set"),
      ...f.enum.map((o) => el("option", { value: String(o) }, String(o))));
    select.value = value === undefined ? "" : String(value);
    return select;
  }
  if (f.type === "boolean") return el("input", { id, name: f.name, type: "checkbox", checked: !!value });
  if (f.type === "integer" || f.type === "number") {
    return el("input", { ...common, type: "number", step: f.type === "integer" ? "1" : "any", min: f.minimum, max: f.maximum, value: value ?? "" });
  }
  const box = el("input", { ...common, type: "text", minLength: f.minLength, maxLength: f.maxLength, value: value ?? "", autocomplete: "off" });
  // Not the pattern attribute: browsers read it in a stricter regex mode and
  // drop a pattern as common as [a-z-] without a word.
  if (f.pattern) {
    const matches = compile(f.pattern);
    const check = () => box.setCustomValidity(box.value === "" || matches(box.value) ? "" : "This isn't in the right format.");
    box.addEventListener("input", check);
    check();
  }
  return box;
}

// compile returns a test for pattern; the server has the last word on one
// JavaScript cannot read.
function compile(pattern) {
  try {
    const re = new RegExp(pattern);
    return (v) => re.test(v);
  } catch {
    return () => true;
  }
}

// typed is a prefilled value, which is text, as the field holds it.
function typed(f, text) {
  if (f.type === "boolean") return text === "true";
  return f.type === "integer" || f.type === "number" ? Number(text) : text;
}

function read(f, form) {
  const n = form.elements[f.name];
  if (f.type === "boolean") return n.checked;
  if (n.value === "") return undefined;
  return f.type === "integer" || f.type === "number" ? Number(n.value) : n.value;
}

// engineView says which engine runs the workflow, linked to it there.
function engineView(engine) {
  if (!engine?.title) return null;
  const tag = engine.href
    ? el("a", { className: "k-badge", href: engine.href, target: "_blank", rel: "noopener", title: `Open in ${engine.title} (new tab)` }, `${engine.title} ↗`)
    : el("span", { className: "k-badge" }, engine.title);
  return el("p", { className: "wf-engine k-muted" }, "Runs on ", tag);
}

// triggersView shows what starts runs without anyone pressing start, as the
// engine has it. Who may pauses and resumes a trigger here, through
// suspend(t, body), which answers the trigger as it is then; anything else
// is changed where the engine keeps it. A pause is an override, as in an
// incident: it takes a reason and, unless the user says otherwise, when it
// ends.
function triggersView(triggers, setSuspended, suspended) {
  // The engine says whether its runs ask the gate; one that does not
  // makes spec.suspend do nothing.
  const ungated = (triggers ?? []).some((t) => t.gated === false);
  const note = suspendedView(suspended, ungated);
  if (!triggers?.length && !note) return null;
  const held = suspended?.enabled && suspended.active && !ungated ? suspended : null;
  return el("section", { className: "wf-triggers" }, el("h2", {}, "Runs automatically"), note,
    ...(triggers ?? []).map((t) => triggerView(t, setSuspended, held)));
}

// suspendedView says what the Workflow's spec.suspend does now: while it
// holds, the gate skips the runs its schedule starts; once its until has
// passed, it should go. Nothing when it is not enabled.
function suspendedView(s, ungated) {
  if (!s?.enabled) return null;
  if (!s.active) {
    return el("p", { className: "k-banner k-tone-warning" }, "The suspension in the Workflow has ended",
      ...(s.until ? [" ", moment(s.until)] : []), ": scheduled runs start again. Remove spec.suspend from the Workflow.");
  }
  if (ungated) {
    return el("p", { className: "k-banner k-tone-warning" }, "Suspended in the Workflow",
      ...(s.until ? [" until ", moment(s.until)] : []), s.reason ? `: ${s.reason}` : "",
      ". This has no effect: its runs don't check kigumi's gate first, so scheduled runs still start. Add ",
      el("code", {}, "kigumi workflow gate"), " as the first step of its runs.");
  }
  return el("p", { className: "k-banner" }, "Suspended in the Workflow",
    ...(s.until ? [" until ", moment(s.until)] : []), s.reason ? `: ${s.reason}` : "",
    ". Scheduled runs are skipped; people can still start it.");
}

const maxNext = 3;
const maxReason = 500;
const HOUR = 3600 * 1000;

// untilChoices are the ends a pause may be given, the first chosen at
// first: an hour, four, a day, the next Monday at 09:00 in the viewer's
// zone (the one they chose, else the browser's), a time of their own in
// it, or none.
function untilChoices(now = new Date()) {
  const w = wall(now);
  w.setUTCHours(9, 0, 0, 0);
  w.setUTCDate(w.getUTCDate() + ((8 - w.getUTCDay()) % 7 || 7));
  const monday = unwall(w);
  return [
    { label: "1 hour", at: () => new Date(Date.now() + HOUR) },
    { label: "4 hours", at: () => new Date(Date.now() + 4 * HOUR) },
    { label: "24 hours", at: () => new Date(Date.now() + 24 * HOUR) },
    { label: `Until ${local.format(monday)}`, at: () => monday },
    { label: "Until a time I choose", custom: true },
    { label: "Until someone resumes it", at: () => null },
  ];
}

// pauseView says who paused t, when, why and until when.
function pauseView(p) {
  if (!p) return null;
  if (p.outside) return el("p", { className: "k-muted" }, "Paused in the engine, outside kigumi, so who paused it and why is unknown.");
  const who = String(p.by ?? "").replace(/^user:/, "").replace(/^default\//, "");
  const parts = [`Paused by ${who || "someone"}`];
  if (p.at) parts.push(" ", moment(p.at));
  parts.push(...(p.until ? [", until ", moment(p.until)] : [", until someone resumes it"]));
  if (p.reason) parts.push(`: ${p.reason}`);
  return el("p", { className: "wf-pause" }, ...parts);
}

// pauseForm asks why and until when, and answers the request's body, or
// null when the user cancels.
function pauseForm(name, done) {
  const choices = untilChoices();
  const reason = el("textarea", { rows: 2, maxLength: maxReason, required: true, placeholder: "Why, for the workflow's team: an incident, a migration, a ticket", "aria-label": "Reason" });
  const until = el("select", { "aria-label": "How long" }, ...choices.map((c, i) => el("option", { value: String(i) }, c.label)));
  // The time is read in the viewer's zone and sent as the moment it is, so
  // it resumes then whatever zone the engine's schedule is in.
  const custom = el("input", { type: "datetime-local", min: toInput(new Date()), "aria-label": `Resumes at, ${timeZone} time` });
  const zone = el("span", { className: "k-muted wf-zone" }, `${timeZone.replaceAll("_", " ")} time (${zoneName()})`);
  const pick = el("span", { className: "wf-pick", hidden: true }, custom, zone);
  until.addEventListener("change", () => { pick.hidden = !choices[Number(until.value)].custom; });
  const error = el("p", { className: "wf-error", role: "alert" });
  const form = el("form", { className: "wf-pause-form", "aria-label": `Pause ${name}` },
    el("p", { className: "wf-pause-title" }, el("strong", {}, `Pause ${name}`)),
    el("p", { className: "k-muted" }, "No runs start while it's paused."),
    el("label", {}, "Reason", reason),
    el("label", {}, "How long", until, pick),
    el("p", { className: "k-muted" }, "It resumes automatically then, unless someone resumes or pauses it before."),
    el("p", { className: "k-muted" }, "Anyone who can see this workflow can read the reason, so keep secrets out of it."),
    error,
    el("div", { className: "k-toolbar" },
      el("button", { type: "submit" }, `Pause ${name}`),
      el("button", { type: "button", className: "secondary", onclick: () => done(null) }, "Cancel")));
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    const why = reason.value.trim();
    if (!why) {
      error.textContent = "Give a reason for pausing.";
      return;
    }
    const c = choices[Number(until.value)];
    const at = c.custom ? fromInput(custom.value) : c.at();
    if (c.custom && (!at || Number.isNaN(at.getTime()))) {
      error.textContent = "Choose when to resume it.";
      return;
    }
    if (c.custom && at <= new Date()) {
      error.textContent = "Choose a time in the future.";
      return;
    }
    const body = { suspended: true, reason: why };
    if (at) body.until = at.toISOString();
    done(body);
  });
  return form;
}

// held is the Workflow's spec.suspend while it holds back the runs t
// starts: those before its until show as skipped.
function triggerView(t, suspend, held) {
  const crons = t.crons ?? [];
  const next = (t.upcoming ?? []).slice(0, maxNext);
  const name = t.title || "Trigger";
  let node;
  const error = el("p", { className: "wf-error", role: "alert" });
  async function send(body, button) {
    if (button) button.disabled = true;
    try {
      node.replaceWith(triggerView(await suspend(t, body), suspend, held));
    } catch (err) {
      if (button) button.disabled = false;
      error.textContent = err.message;
    }
  }
  const ask = el("div");
  function toggle(e) {
    const button = e.currentTarget;
    if (t.suspended) {
      send({ suspended: false }, button);
      return;
    }
    if (ask.firstChild) return;
    // The form stands in for the button until it is sent or cancelled.
    button.hidden = true;
    ask.replaceChildren(pauseForm(name.toLowerCase(), (body) => {
      ask.replaceChildren();
      button.hidden = false;
      if (body) send(body, button);
    }));
    ask.querySelector("textarea")?.focus();
  }
  node = el("div", { className: "wf-trigger" },
    el("p", { className: "wf-trigger-head" }, el("strong", {}, name),
      t.suspended ? el("span", { className: "k-badge k-tone-warning" }, "Paused") : null,
      t.canSuspend ? el("button", { type: "button", className: "wf-trigger-toggle k-small", onclick: toggle }, t.suspended ? "Resume" : "Pause") : null),
    t.suspended ? pauseView(t.pause) : null,
    crons.length ? el("p", {}, ...crons.flatMap((c, i) => [i ? ", " : null, el("code", {}, c)]), t.timezone ? ` in ${t.timezone}` : null) : null,
    t.description ? el("p", { className: "k-muted" }, t.description) : null,
    nextView(next, t.timezone, held),
    ask,
    error);
  return node;
}

// repoTriggersView shows what a Workflow's repository triggers did with the
// changes the scm plugin heard of: the pull requests from forks waiting for
// approval, which who may approves or refuses here, and the latest
// decisions. Nothing for a Workflow whose triggers never decided anything.
function repoTriggersView(call, path) {
  const section = el("section", { className: "wf-triggers wf-repo", hidden: true }, el("h2", {}, "Repository triggers"));
  const waiting = el("div");
  const activity = el("div");
  section.append(waiting, activity);
  const get = async (p) => {
    const res = await call(p, { headers: { Accept: "application/json" } });
    const body = await res.json().catch(() => null);
    if (!res.ok) throw new Error(body?.error?.message ?? `HTTP ${res.status}`);
    return body;
  };
  const size = 25;
  const cursors = new Cursors(`trigger-activity${path}`);
  const list = el("ul", { className: "wf-activity" });
  const pages = el("div");
  const failed = el("p", { className: "wf-error", role: "alert" });
  async function page(p = cursors.page) {
    failed.textContent = "";
    try {
      const cursor = cursors.cursor(p);
      const ans = await get(`${path}/triggers/activity?limit=${size}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`);
      cursors.shown(p, ans.items.length, ans.nextCursor ?? "");
      list.replaceChildren(...ans.items.map(decisionView));
      pages.replaceChildren(ans.items.length === 0 && p === 1 ? "" : pager({
        page: p, pages: cursors.pages, more: cursors.more, hasNext: Boolean(ans.nextCursor),
        start: cursors.start(p), count: ans.items.length, label: "Pages of trigger activity",
        on: { page: (n) => page(n) },
      }));
      if (list.childElementCount) section.hidden = false;
    } catch (err) {
      failed.textContent = `Couldn't load trigger activity: ${err.message}. Try again.`;
    }
  }
  async function approvals() {
    let ans;
    try {
      ans = await get(`${path}/triggers/approvals`);
    } catch {
      return; // triggers off: the activity says why, or nothing shows
    }
    waiting.replaceChildren(...ans.items.map((a) => approvalView(a, a.canApprove ?? ans.canApprove, decide)));
    if (ans.items.length) section.hidden = false;
  }
  async function decide(a, approve, reason, error) {
    const res = await call(`${path}/triggers/approvals/${encodeURIComponent(a.id)}`, {
      method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify(reason ? { approve, reason } : { approve }),
    });
    const ans = await res.json().catch(() => null);
    if (!res.ok) {
      error.textContent = `Couldn't ${approve ? "approve" : "refuse"} it: ${ans?.error?.message ?? `HTTP ${res.status}`}.`;
      return;
    }
    cursors.reset();
    await Promise.all([approvals(), page(1)]);
  }
  activity.append(el("h3", {}, "Activity"), list, pages, failed);
  approvals();
  page();
  return section;
}

// approvalWhat says what an approval's runs are for.
function approvalWhat(a) {
  const pr = a.href ? el("a", { href: a.href, target: "_blank", rel: "noopener" }, `#${a.pullRequest} ↗`) : `#${a.pullRequest}`;
  const sha = a.sha ? [" (", el("code", {}, a.sha.slice(0, 12)), ")"] : [];
  switch (a.type) {
    case "pullRequest":
      return ["pull request ", pr, a.title ? ` ${a.title}` : null, a.kind === "fork" ? " from a fork" : ` into ${a.ref}`, a.actor ? `, pushed by ${a.actor}` : null, ...sha];
    case "tag":
      return [`tag ${a.ref}`, ...sha];
    case "workflowRun":
      return [`run ${a.run?.id} of ${a.run?.workflow}, which ${a.run?.status}`];
    default:
      return [`push to ${a.ref}`, a.actor ? ` by ${a.actor}` : null, ...sha];
  }
}

// approvalView is a change waiting for someone to approve its runs: a
// pull request from a fork, whose code they read first, or a trigger's
// with approval: required.
function approvalView(a, canApprove, decide) {
  const error = el("p", { className: "wf-error", role: "alert" });
  const reason = el("input", { type: "text", maxLength: 500, placeholder: "Reason (optional)", "aria-label": "Reason" });
  const act = (approve) => (e) => {
    e.currentTarget.disabled = true;
    decide(a, approve, reason.value.trim(), error).finally(() => { e.currentTarget.disabled = false; });
  };
  return el("div", { className: "wf-approval k-banner k-tone-warning" },
    el("p", {}, el("strong", {}, "Waiting for approval: "), ...approvalWhat(a), ` · trigger ${a.trigger}`),
    a.entities?.length ? el("p", { className: "k-muted" }, `For ${a.entities.join(", ")}`) : null,
    el("p", { className: "k-muted" },
      a.kind === "fork" ? "Read the change on the git host before approving: approved, its runs start with the trigger's service account. Expires " : "Approved, its runs start with the trigger's service account. Expires ",
      moment(a.expires), "."),
    canApprove
      ? el("div", { className: "k-toolbar" }, reason,
        el("button", { type: "button", className: "k-small", onclick: act(true) }, "Approve"),
        el("button", { type: "button", className: "k-small secondary", onclick: act(false) }, "Refuse"))
      : el("p", { className: "k-muted" }, "You don't have permission to approve these runs."),
    error);
}

const decisionTones = { started: "k-tone-ok", failed: "k-tone-danger", waiting: "k-tone-warning", skipped: "" };
const decisionLabels = { started: "Started", failed: "Failed", waiting: "Waiting", skipped: "Skipped" };

// decisionView is one trigger's decision about one change.
function decisionView(d) {
  const what = d.type === "pullRequest" ? `pull request #${d.pullRequest} into ${d.ref}`
    : d.type === "tag" ? `tag ${d.ref}`
    : d.type === "workflowRun" ? `run ${d.event} ended`
    : `push to ${d.ref}`;
  return el("li", {},
    el("span", { className: `k-badge ${decisionTones[d.result] ?? ""}`, title: d.reason }, decisionLabels[d.result] ?? d.result),
    " ", el("strong", {}, d.trigger), ": ", what,
    d.sha ? [" ", el("code", {}, d.sha.slice(0, 7))] : null,
    d.actor ? ` by ${d.actor}` : null,
    d.entity ? ` for ${d.entity}` : null,
    " · ", moment(d.time),
    el("span", { className: "k-muted" }, ` — ${d.message || d.reason}`));
}

const local = formatter({ weekday: "short", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", timeZoneName: "short" });

// nextView is the next runs the schedule starts, those held, the
// Workflow's spec.suspend, holds back struck through as skipped: said once
// when all are.
function nextView(next, zone, held) {
  if (!next.length) return null;
  const skipped = (iso) => Boolean(held) && (!held.until || new Date(iso) < new Date(held.until));
  const all = next.every(skipped);
  const run = (iso) => {
    if (!skipped(iso)) return moment(iso, zone);
    return el("span", { className: "wf-skipped" }, el("s", {}, moment(iso, zone)), all ? null : " (skipped)");
  };
  return el("p", {}, "Next: ", ...next.flatMap((iso, i) => [i ? " · " : null, run(iso)]),
    all ? el("span", { className: "wf-skipped" }, " — all skipped while suspended") : null);
}

// moment is a time in the viewer's zone, and in the trigger's on hover.
function moment(iso, zone) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  // Unset for a zone this browser doesn't know.
  const f = zone ? formatterIn(zone, { dateStyle: "medium", timeStyle: "short" }) : null;
  const there = f ? `${f.format(d)} (${zone})` : undefined;
  return el("time", { dateTime: iso, title: there }, local.format(d));
}

// startForm draws a workflow's form with o:
// - namespace, name and entity (a ref, or nothing), the workflow and who for;
// - call(path, init), the fetch of the plugin's workflows API;
// - show(...nodes), which puts nodes in place;
// - top(workflow), what goes above the description;
// - finish(run), what goes under the message once the run has started;
// - history, whether the browser's Back walks the steps.
export async function startForm(o) {
  const { show } = o;
  const path = `/${encodeURIComponent(o.namespace)}/${encodeURIComponent(o.name)}`;
  const query = o.entity ? `?entity=${encodeURIComponent(o.entity)}` : "";
  const res = await o.call(path + query, { headers: { Accept: "application/json" } });
  const answer = await res.json().catch(() => null);
  if (!res.ok) throw new Error(answer?.error?.message ?? `Something went wrong (HTTP ${res.status}).`);
  const { workflow, pages, canStart, prefill, entity, triggers, engine, suspend: suspended } = answer;
  async function suspend(t, body) {
    const res = await o.call(`${path}/triggers/${encodeURIComponent(t.id)}/suspended`, {
      method: "PUT", headers: { "Content-Type": "application/json", Accept: "application/json" }, body: JSON.stringify(body),
    });
    const ans = await res.json().catch(() => null);
    if (!res.ok) throw new Error(ans?.error?.message ?? `Something went wrong (HTTP ${res.status}).`);
    return ans;
  }
  const head = [...o.top(workflow), engineView(engine), workflow.description ? el("p", {}, workflow.description) : null,
    entity ? el("p", { className: "k-muted" }, `For ${entity}`) : null, triggersView(triggers, suspend, suspended), repoTriggersView(o.call, path)];
  if (!canStart) {
    show(...head.filter(Boolean), banner("You don't have permission to start this workflow.", "warning"));
    return;
  }

  const values = {};
  for (const p of pages) for (const f of p.fields) if (f.default !== undefined) values[f.name] = f.default;
  // What the entity fills in is not the user's to change.
  const locked = (f) => Object.hasOwn(prefill, f.name);
  for (const p of pages) for (const f of p.fields) if (locked(f)) values[f.name] = typed(f, prefill[f.name]);
  // An entity or picker field's labels, by value, as the picker named what
  // was picked.
  const titles = new Map();
  let errors = {};
  let notice = "";
  let at = 0;
  const id = runId();
  const review = pages.length;

  const steps = () => el("ol", { className: "wf-steps", "aria-label": "Steps" },
    ...[...pages.map((p) => p.title), "Review"].map((title, i) => {
      const body = [el("span", { className: "n" }, String(i + 1)), el("span", {}, title)];
      return el("li", { "aria-current": i === at ? "step" : null },
        i < at ? el("button", { type: "button", onclick: () => go(i) }, ...body) : el("span", { style: "display:contents" }, ...body));
    }));

  // go shows step i and, on a page, remembers it for the browser's Back.
  function go(i) {
    at = i;
    if (o.history) history.pushState({ step: i }, "");
    draw(true);
  }
  const back = () => (o.history ? history.back() : go(at - 1));
  if (o.history) {
    addEventListener("popstate", (e) => {
      at = e.state?.step ?? 0;
      draw(true);
    });
    history.replaceState({ step: 0 }, "");
  }

  // entityPicker draws an entity field as a <kigumi-picker> of the field
  // picker, wrapping the input whose value the form reads: the refs,
  // comma-separated. Its attributes are set one by one, as the element's
  // properties are not the attributes. The server checks every ref again.
  function entityPicker(f) {
    const box = el("input", { id: `f-${f.name}`, name: f.name, type: "text", autocomplete: "off", value: values[f.name] ?? "" });
    const picker = el("kigumi-picker", {}, box);
    const attrs = {
      source: f.entity.source, workflow: `workflow:${o.namespace}/${o.name}`, field: f.name, target: o.entity || null,
      multiple: f.entity.multiple, max: f.entity.multiple ? f.entity.maxItems : null,
      required: !!f.required, readonly: locked(f),
      // The controls whose values narrow what it offers, named as the form names them.
      depends: f.entity.depends?.length ? f.entity.depends.join(" ") : null,
    };
    for (const [k, v] of Object.entries(attrs)) {
      if (v !== null && v !== false) picker.setAttribute(k, v === true ? "" : String(v));
    }
    picker.addEventListener("kigumi:pick", (e) => titles.set(e.detail.value, e.detail.label));
    return { box, picker };
  }

  // valuePicker draws a picker field as a <kigumi-picker> with one
  // <kigumi-picker-source>, the field's picker, whose attributes other than
  // name and source are its parameters: on the source, not the picker, so
  // a parameter named like one of the picker's own attributes still goes.
  // The engine asks the picker about every value again.
  function valuePicker(f) {
    const p = f.picker;
    const box = el("input", { id: `f-${f.name}`, name: f.name, type: "text", autocomplete: "off", value: values[f.name] ?? "" });
    const source = document.createElement("kigumi-picker-source");
    if (p.name) source.setAttribute("name", p.name);
    else source.setAttribute("source", p.source);
    for (const [k, v] of Object.entries(p.params ?? {})) source.setAttribute(k, v);
    const picker = el("kigumi-picker", {}, source, box);
    const attrs = {
      multiple: p.multiple, max: p.multiple ? p.maxItems : null,
      required: !!f.required, readonly: locked(f),
      depends: p.depends?.length ? p.depends.join(" ") : null,
    };
    for (const [k, v] of Object.entries(attrs)) {
      if (v !== null && v !== false) picker.setAttribute(k, v === true ? "" : String(v));
    }
    picker.addEventListener("kigumi:pick", (e) => titles.set(e.detail.value, e.detail.label));
    return { box, picker };
  }

  function fieldRow(f) {
    const help = f.description ? el("p", { className: "wf-help" }, f.description) : null;
    const error = errors[f.name] ? el("p", { className: "wf-error" }, sentence(errors[f.name])) : null;
    if (f.entity) {
      const { box, picker } = entityPicker(f);
      return el("div", { className: "wf-field" }, el("label", { htmlFor: box.id }, label(f)), picker, help, error);
    }
    if (f.picker?.unfilled) {
      // The entity the run is for has nothing to fill the picker's
      // parameters with, so the field takes nothing.
      const box = el("input", { id: `f-${f.name}`, name: f.name, type: "text", value: "", disabled: true });
      const why = el("p", { className: "wf-help" }, o.entity
        ? `Not available for this entity: it has no ${f.picker.unfilled}.`
        : "Start this workflow from an entity's Workflows tab to choose this.");
      return el("div", { className: "wf-field" }, el("label", { htmlFor: box.id }, label(f)), box, why, help, error);
    }
    if (f.picker) {
      const { box, picker } = valuePicker(f);
      return el("div", { className: "wf-field" }, el("label", { htmlFor: box.id }, label(f)), picker, help, error);
    }
    const control = input(f, values[f.name]);
    control.disabled = locked(f);
    if (f.type === "boolean") {
      return el("div", { className: "wf-field wf-check" }, el("label", {}, control, label(f)), help, error);
    }
    return el("div", { className: "wf-field" }, el("label", { htmlFor: control.id }, label(f)), control, help, error);
  }

  // carried are the values of fields on other pages that a picker on this
  // page depends on, as hidden controls of the form, which is where the
  // picker reads them, with their labels, by which it names one to fill
  // first. A form shows one page at a time.
  function carried(p) {
    const here = new Set(p.fields.map((f) => f.name));
    const names = new Set(p.fields.flatMap((f) => f.entity?.depends ?? f.picker?.depends ?? []).filter((n) => !here.has(n)));
    const byName = new Map(pages.flatMap((q) => q.fields).map((f) => [f.name, f]));
    return [...names].map((n) => el("input", { type: "hidden", name: n, value: values[n] ?? "", "data-label": byName.has(n) ? label(byName.get(n)) : n }));
  }

  function pageForm(p) {
    const heading = el("h2", { tabIndex: -1 }, p.title);
    // Not a submit: a dialog's sandboxed frame does not allow forms.
    const next = () => {
      if (!form.reportValidity()) return;
      for (const f of p.fields) {
        if (!locked(f)) values[f.name] = read(f, form);
        delete errors[f.name];
      }
      go(at + 1);
    };
    const form = el("form", {
      className: "k-form",
      onsubmit: (e) => e.preventDefault(),
      onkeydown: (e) => {
        // An Enter a control used, such as a picker picking, is not a step.
        if (e.key !== "Enter" || e.defaultPrevented || !(e.target instanceof HTMLInputElement)) return;
        e.preventDefault();
        next();
      },
    }, ...p.fields.map(fieldRow), ...carried(p),
    el("div", { className: "wf-nav k-toolbar" },
      at > 0 ? el("button", { type: "button", className: "secondary", onclick: back }, "Back") : null,
      el("button", { type: "button", onclick: next }, "Next")));
    return el("section", { className: "wf-page" }, heading, form);
  }

  function reviewPage() {
    const heading = el("h2", { tabIndex: -1 }, "Review");
    const groups = pages.flatMap((p, i) => [
      el("h3", {}, p.title, el("button", { type: "button", className: "secondary k-small", onclick: () => go(i) }, "Edit")),
      el("dl", {}, ...p.fields.flatMap((f) => [el("dt", {}, label(f)), el("dd", {}, text(f, values[f.name], titles))])),
    ]);
    const start = el("button", { type: "button", onclick: () => submit(start) }, "Start workflow");
    return el("section", { className: "wf-page wf-review" }, heading, notice ? banner(notice, "danger") : null, ...groups,
      el("div", { className: "wf-nav k-toolbar" }, el("button", { type: "button", className: "secondary", onclick: back }, "Back"), start));
  }

  async function submit(button) {
    button.disabled = true;
    button.textContent = "Starting…";
    notice = "";
    try {
      const res = await o.call(`${path}/runs`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id, values, entity: o.entity || undefined }),
      });
      const body = await res.json().catch(() => null);
      if (res.ok) {
        done(body);
        return;
      }
      const fields = body?.error?.fields ?? {};
      errors = fields;
      notice = body?.error?.message ?? `Something went wrong (HTTP ${res.status}).`;
      const bad = pages.findIndex((p) => p.fields.some((f) => fields[f.name]));
      if (bad >= 0) go(bad);
      else draw(true);
    } catch {
      notice = "Couldn't reach the server. Nothing was lost; try again.";
      draw(true);
    }
  }

  function done(run) {
    const heading = el("h2", { tabIndex: -1 }, "Started");
    show(...head.filter(Boolean), el("section", { className: "wf-page" }, heading,
      el("p", {}, `${workflow.title} is running.`), ...o.finish(run)));
    heading.focus();
  }

  function draw(focus) {
    const body = at < review ? pageForm(pages[at]) : reviewPage();
    show(...head.filter(Boolean), steps(), body);
    if (focus) body.querySelector("h2").focus();
  }
  draw(false);
}
