// The Triggers tab of a Workflow's catalog page (catalog-entity-ui.v1):
// one table of what starts its runs without anyone pressing start (the
// engine's schedules, the Workflow's own repository, image, run and
// event triggers), their state and their last decision. A trigger's row opens in
// place to what it decided about each change, the changes that started
// nothing first. Pausing is the engine's, so the tab only says when the
// engine has the workflow paused; runs waiting at a step for approval are
// on the Runs tab. Pull requests from forks waiting for approval are a line
// above the table. Plain markup in its own light DOM, drawn with the kit.

import { banner, el } from "./form.js";
import { formatter, formatterIn } from "/_kigumi/ui/time.js";
import { Cursors, pager } from "/_kigumi/ui/pager.js";

const TAB = "workflows-triggers-tab";

// The page draws the tab with the kit alone, so an empty alert is hidden
// rather than styled away.
const alertBox = () => el("p", { className: "k-error", role: "alert", hidden: true });
function say(p, text) {
  p.textContent = text;
  p.hidden = !text;
}

// person is an identity ref as people read it: alice for
// user:default/alice.
const person = (text) => String(text).replace(/\b(user|serviceaccount):default\//g, "");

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

// held is the Workflow's spec.suspend while it holds back the runs its
// schedule starts, unless the engine's runs don't ask the gate.
function heldBy(suspended, ungated) {
  return suspended?.enabled && suspended.active && !ungated ? suspended : null;
}

// catalogPath is the catalog page of an entity ref, kind:namespace/name.
function catalogPath(ref) {
  const m = /^([^:]+):([^/]+)\/(.+)$/.exec(ref ?? "");
  return m ? `/catalog/${m.slice(1).map(encodeURIComponent).join("/")}` : null;
}

// entityLink is an entity by name, linked to its catalog page.
function entityLink(ref) {
  const path = catalogPath(ref);
  return path ? el("a", { href: path, title: ref }, ref.slice(ref.lastIndexOf("/") + 1)) : ref;
}

// forkView is a pull request from a fork waiting for someone to read its
// change and approve its runs, in a line.
function forkView(a, decide) {
  const error = alertBox();
  const reason = el("input", { type: "text", maxLength: 500, placeholder: "Reason (optional)", "aria-label": "Reason" });
  const act = (approve) => (e) => {
    const button = e.currentTarget;
    button.disabled = true;
    decide(a, approve, reason.value.trim(), error).finally(() => { button.disabled = false; });
  };
  const pr = a.href ? el("a", { href: a.href, target: "_blank", rel: "noopener" }, `#${a.pullRequest} ↗`) : `#${a.pullRequest}`;
  return el("div", { className: "k-banner k-tone-warning" },
    el("div", { className: "k-toolbar" },
      el("span", {}, el("strong", {}, "Pull request "), pr, a.title ? ` ${a.title}` : null, " from a fork",
        a.actor ? `, pushed by ${a.actor}` : null, ...(a.sha ? [" (", el("code", {}, a.sha.slice(0, 7)), ")"] : []),
        ` waits for approval · ${a.trigger}`),
      a.canApprove ? reason : null,
      a.canApprove ? el("button", { type: "button", className: "k-small", onclick: act(true), title: "Read the change on the git host first" }, "Approve") : null,
      a.canApprove ? el("button", { type: "button", className: "k-small secondary", onclick: act(false) }, "Refuse") : null),
    error);
}

const decisionTones = { started: "k-tone-ok", failed: "k-tone-danger", waiting: "k-tone-warning", skipped: "" };
const dash = () => el("span", { className: "k-muted" }, "—");
const decisionLabels = { started: "Started", failed: "Failed", waiting: "Waiting", skipped: "Skipped" };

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


// decisionsView is what one trigger decided, newest first, a page at a
// time.
function decisionsView(call, path, name) {
  const size = 10;
  const cursors = new Cursors(`trigger-decisions${path}#${name}`);
  const shows = [
    { label: "Everything", results: [] },
    { label: "Didn't start", results: ["skipped", "failed", "waiting"] },
    { label: "Started", results: ["started"] },
  ];
  const show = el("select", { "aria-label": "Show" }, ...shows.map((s, i) => el("option", { value: String(i) }, s.label)));
  const body = el("tbody");
  const head = el("thead");
  const table = el("table", {}, head, body);
  const empty = el("p", { className: "k-muted", hidden: true }, "Nothing to show from the last week.");
  const pages = el("div");
  const failed = alertBox();
  async function page(p = cursors.page) {
    say(failed, "");
    const q = new URLSearchParams({ limit: String(size), trigger: name });
    const cursor = cursors.cursor(p);
    if (cursor) q.set("cursor", cursor);
    for (const r of shows[Number(show.value)].results) q.append("result", r);
    try {
      const ans = await get(call, `${path}/triggers/activity?${q}`);
      cursors.shown(p, ans.items.length, ans.nextCursor ?? "");
      // For: only for a Workflow whose runs are for entities.
      const withEntity = ans.items.some((d) => d.entity || d.entityHidden);
      head.replaceChildren(el("tr", {}, ...["Result", "Change", ...(withEntity ? ["For"] : []), "When", ""].map((h) => el("th", { scope: "col" }, h))));
      body.replaceChildren(...ans.items.map((d) => decisionRow(d, withEntity)));
      table.hidden = !ans.items.length;
      empty.hidden = Boolean(ans.items.length);
      pages.replaceChildren(ans.items.length === 0 && p === 1 ? "" : pager({
        page: p, pages: cursors.pages, more: cursors.more, hasNext: Boolean(ans.nextCursor),
        start: cursors.start(p), count: ans.items.length, label: `Pages of ${name}'s changes`,
        on: { page: (n) => page(n) },
      }));
    } catch (err) {
      say(failed, `Couldn't load what ${name} decided: ${err.message}. Try again.`);
    }
  }
  show.addEventListener("change", () => { cursors.reset(); page(1); });
  page(1);
  return el("div", {}, el("div", { className: "k-toolbar" }, el("label", {}, "Show ", show)), table, empty, pages, failed);
}

// deliveryLabels are the delivery events tools send, by type.
const deliveryLabels = {
  "pipelinerun.finished": "Pipeline run finished", "taskrun.finished": "Task run finished", "change.merged": "Change merged",
  "artifact.published": "Artifact published", "service.deployed": "Service deployed", "testsuiterun.finished": "Test suite run finished",
  "incident.detected": "Incident detected", "incident.resolved": "Incident resolved",
};

// deliveryView is a delivery event in a line: what happened, where, to
// which entity, and how it ended. An entity in the For column isn't said
// twice.
function deliveryView(d) {
  return [deliveryLabels[d.type],
    d.environment ? ` in ${d.environment}` : null,
    d.subjectHidden ? ". You don't have permission to see its details." : null,
    ...(d.subject && !d.entity ? [": ", entityLink(d.subject)] : []),
    d.outcome ? ` · ${d.outcome}` : null];
}

// decisionRow is one trigger's decision about one change, and the run it
// started, on the Runs tab of the entity it is for (or the Workflow's).
function decisionRow(d, withEntity) {
  const what = d.type === "pullRequest" ? [`Pull request #${d.pullRequest} into ${d.ref}`]
    : d.type === "tag" ? [`Tag ${d.ref}`]
    : d.type === "image" ? [`Image tag ${d.ref}`, ...(d.digest ? [" ", el("code", { title: `${d.image ?? ""}@${d.digest}` }, d.digest.replace(/^sha256:/, "").slice(0, 12))] : [])]
    : d.type === "workflowRun" ? [`Run ${d.event} ended`]
    : deliveryLabels[d.type] ? deliveryView(d)
    : [`Push to ${d.ref}`];
  const label = decisionLabels[d.result] ?? d.result;
  const message = person(d.message || d.reason);
  const page = catalogPath(d.entity || d.workflow);
  const run = d.run && d.engine && page
    ? el("a", { href: `${page}/-/workflows/runs#run=${encodeURIComponent(d.engine)}/${encodeURIComponent(d.run)}` }, "View the run")
    : null;
  return el("tr", {},
    el("td", {}, el("span", { className: `k-badge ${decisionTones[d.result] ?? ""}`, title: d.reason }, label)),
    el("td", {}, el("div", {}, ...what, ...(d.sha ? [" ", el("code", { title: d.sha }, d.sha.slice(0, 7))] : []), d.actor ? ` by ${d.actor}` : null),
      message && message !== label ? el("div", { className: "k-muted" }, message) : null),
    withEntity ? el("td", {}, d.entity ? entityLink(d.entity) : el("span", { className: "k-muted" }, d.entityHidden ? "An entity you can't read" : "—")) : null,
    el("td", {}, moment(d.time)),
    el("td", {}, run));
}

async function get(call, p) {
  const res = await call(p, { headers: { Accept: "application/json" } });
  const body = await res.json().catch(() => null);
  if (!res.ok) throw new Error(body?.error?.message ?? `HTTP ${res.status}`);
  return body;
}

// forksView is the pull requests from forks waiting for approval, a line
// each, oldest first; deciding one refreshes the tab.
function forksView(call, path, done) {
  const section = el("div", { hidden: true });
  async function decide(a, approve, reason, error) {
    const res = await call(`${path}/triggers/approvals/${encodeURIComponent(a.id)}`, {
      method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify(reason ? { approve, reason } : { approve }),
    });
    const ans = await res.json().catch(() => null);
    if (!res.ok) {
      say(error, `Couldn't ${approve ? "approve" : "refuse"} it: ${ans?.error?.message ?? `HTTP ${res.status}`}.`);
      return;
    }
    await load();
    done();
  }
  async function load() {
    let ans;
    try {
      ans = await get(call, `${path}/triggers/approvals`);
    } catch {
      return; // repository triggers off: nothing waits
    }
    section.replaceChildren(...ans.items.map((a) => forkView({ ...a, canApprove: a.canApprove ?? ans.canApprove }, decide)));
    section.hidden = !ans.items.length;
  }
  load();
  return section;
}

// lastDecisions is each of the Workflow's own triggers' latest decision.
async function lastDecisions(call, path) {
  const last = new Map();
  try {
    const ans = await get(call, `${path}/triggers/activity?limit=100`);
    for (const d of ans.items) if (!last.has(d.trigger)) last.set(d.trigger, d);
  } catch {
    // repository triggers off: none decided
  }
  return last;
}

// triggerLabels are the kinds of trigger, by the engine's type or what a
// Workflow's own takes.
const triggerLabels = {
  cron: "Cron", push: "Push", pullRequest: "Pull request", tag: "Tag", image: "Image push", workflowRun: "Workflow run", event: "Event",
};

// triggersTable is the one table of the tab: a row per trigger, a
// Workflow's own with an Activity button that opens its decisions in
// place: a word, as an arrow beside a trigger reads as starting it.
function triggersTable(call, path, triggers, held, last) {
  const cols = ["Trigger", "Type", "On", "State", "Last decision", ""];
  const body = el("tbody");
  for (const t of triggers) {
    const own = (t.id ?? "").startsWith("kigumi:");
    const name = own ? t.id.slice(7) : t.title || t.id;
    const d = own ? last.get(name) : null;
    const crons = t.crons ?? [];
    const on = crons.length
      ? [el("div", {}, ...crons.flatMap((c, i) => [i ? ", " : null, el("code", {}, c)]), t.timezone ? ` in ${t.timezone}` : null),
        nextView((t.upcoming ?? []).slice(0, maxNext), t.timezone, held)]
      : [t.description ?? ""];
    const state = t.suspended ? el("span", { className: "k-badge k-tone-warning", title: "Paused in the engine: resume it there" }, "Paused")
      : el("span", { className: "k-badge k-tone-ok" }, "Active");
    const lastCell = d
      ? [el("span", { className: `k-badge ${decisionTones[d.result] ?? ""}`, title: d.reason }, decisionLabels[d.result] ?? d.result), " ",
        ...(d.message && d.message !== decisionLabels[d.result] ? [el("span", { className: "k-muted" }, person(d.message)), " "] : []), moment(d.time)]
      : [own ? el("span", { className: "k-muted" }, "Nothing yet this week") : dash()];
    const detail = el("tr", { hidden: true }, el("td", { colSpan: cols.length }));
    let opened = false;
    const toggle = own ? el("button", { type: "button", className: "k-small secondary", "aria-expanded": "false", "aria-label": `Activity of ${name}`, title: "What started a run, and what didn't" }, "Activity") : null;
    toggle?.addEventListener("click", () => {
      const open = detail.hidden;
      detail.hidden = !open;
      toggle.setAttribute("aria-expanded", String(open));
      toggle.textContent = open ? "Hide" : "Activity";
      toggle.setAttribute("aria-label", `${open ? "Hide activity" : "Activity"} of ${name}`);
      if (open && !opened) {
        opened = true;
        detail.firstChild.replaceChildren(decisionsView(call, path, name));
      }
    });
    body.append(
      el("tr", {},
        el("td", {}, el("strong", {}, name)),
        el("td", {}, (t.on?.length ? t.on : [t.type]).map((k) => triggerLabels[k] ?? k).join(", ")),
        el("td", {}, ...on),
        el("td", {}, state),
        el("td", {}, ...lastCell),
        el("td", {}, toggle)),
      detail);
  }
  return el("table", {}, el("thead", {}, el("tr", {}, ...cols.map((h) => el("th", { scope: "col" }, h)))), body);
}

class Tab extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (!this.kigumi || this.#started) return;
    this.#started = true;
    this.replaceChildren(el("p", { className: "k-muted" }, "Loading…"));
    this.#render().catch((err) => this.replaceChildren(banner(`Couldn't load the triggers: ${err.message}. Try again.`, "danger")));
  }

  async #render() {
    const k = this.kigumi;
    const m = /^workflow:([^/]+)\/(.+)$/.exec(k.entityRef ?? "");
    if (!m) throw new Error("this tab is for Workflows");
    const path = `/${encodeURIComponent(m[1])}/${encodeURIComponent(m[2])}`;
    const call = (p, init) => k.fetch(`/workflows${p}`, init);
    const answer = await get(call, path);
    const { triggers = [], suspend: suspended, engine } = answer;
    // The engine says whether its runs ask the gate; one that does not
    // makes spec.suspend do nothing.
    const ungated = triggers.some((t) => t.gated === false);
    const engineName = engine?.title || "the engine";
    const paused = answer.suspended
      ? el("p", { className: "k-banner k-tone-warning" }, `Paused in ${engineName}: nothing starts on its own until it's resumed there. `,
        engine?.href ? el("a", { href: engine.href, target: "_blank", rel: "noopener" }, `Open in ${engineName} ↗`) : null)
      : null;
    const render = async () => {
      const last = await lastDecisions(call, path);
      table.replaceChildren(triggers.length
        ? triggersTable(call, path, triggers, heldBy(suspended, ungated), last)
        : el("p", { className: "k-muted" }, "Nothing starts this workflow on its own: people start its runs."));
    };
    const table = el("div");
    const forks = forksView(call, path, render);
    this.replaceChildren(...[paused, suspendedView(suspended, ungated), forks, table].filter(Boolean));
    await render();
  }
}

if (!customElements.get(TAB)) customElements.define(TAB, Tab);
