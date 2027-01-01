// How a catalog entity stands on security (catalog-entity-ui.v1): a card with
// what to fix first, and a dialog with every problem. Plain markup in its own
// light DOM, drawn with the kit, so the page can draw it (kit mode).

import { pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";
import { badge, count, due, el, joined, LEVELS, number, problem, STATES } from "./levels.js";

// What is shown is asked for again every POLL.
const POLL = 60 * 1000;
const TYPING = 300;
const SIZE = 25;

async function get(kigumi, path) {
  const r = await kigumi.fetch(path, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

// todo is one step in words, and what it is for.
function todo(s) {
  const more = s.fixes > 1 ? `Fixes ${count(s.fixes, "problem", "problems")}` : "";
  const words = {
    image: "Update the base image",
    package: `Update ${s.package}${s.to ? ` to ${s.to}` : ""}`,
    secret: `Replace the secret in ${s.path || "the code"}`,
    code: s.path ? `Fix the code in ${s.path}` : "Fix the code",
    none: `No fix yet for ${s.package}`,
  }[s.do];
  return el("li", {}, el("div", { class: "k-title" }, el("strong", {}, words), badge(s.first.level)),
    el("p", { class: "k-meta" }, joined(due(s.first), more, (s.do === "code" && s.first.title) || s.first.id)));
}

const scanned = (got) => {
  const tools = [...new Set(got.scans.filter((s) => s.counts).map((s) => s.tool))];
  const at = got.entity.oldestScanAt;
  return at ? `Scanned ${format(at)}${tools.length ? ` by ${new Intl.ListFormat("en").format(tools)}` : ""}` : "";
};

function notes(got) {
  const e = got.entity;
  return [
    e.scanned ? null : el("p", { class: "k-banner k-tone-warning" }, got.images > got.unscannedImages && got.unscannedImages ? `${number(got.unscannedImages)} of its ${number(got.images)} images aren't scanned. ` : "Not scanned, so it can have problems that aren't shown. ", e.message ?? ""),
    e.running || !got.images ? null : el("p", { class: "k-meta" }, "This is the newest image in its registry. No deployment of it is known."),
  ];
}

const LINES = (c) => LEVELS.filter((l) => c[l]).map((l) => el("span", { class: `k-badge ${STATES[l][1]}` }, `${number(c[l])} ${STATES[l][0].toLowerCase()}`));

class Summary extends HTMLElement {
  #started = false;
  #timer = 0;
  #shown = ""; // the answer drawn

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.#shown = "";
    this.replaceChildren(el("p", { class: "k-muted" }, "Loading…"));
    this.#load();
  }

  disconnectedCallback() {
    clearTimeout(this.#timer);
    this.#started = false;
  }

  async #load() {
    clearTimeout(this.#timer);
    try {
      const got = await get(this.kigumi, `/entity?ref=${encodeURIComponent(this.kigumi.entityRef)}`);
      const now = JSON.stringify(got);
      if (now === this.#shown) return; // what someone opened stays open
      this.#shown = now;
      this.replaceChildren(...this.#draw(got).filter(Boolean));
    } catch (err) {
      this.#shown = "";
      const again = el("button", { type: "button", class: "secondary k-small" }, "Try again");
      again.addEventListener("click", () => this.#load());
      this.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load security problems: ${err.message}`), again);
    } finally {
      clearTimeout(this.#timer);
      if (this.#started) this.#timer = setTimeout(() => this.#load(), POLL);
    }
  }

  #draw(got) {
    const c = got.entity.counts;
    const open = LEVELS.reduce((n, l) => n + c[l], 0);
    const all = el("button", { type: "button", class: "secondary k-small" }, "See all problems");
    all.addEventListener("click", () => this.kigumi.dialog.open({ element: "security-problems", title: "Security problems", size: "large", data: {} }));
    return [
      ...notes(got),
      open ? el("p", { class: "k-toolbar" }, ...LINES(c), c.late ? el("span", { class: "k-badge k-tone-danger" }, `${number(c.late)} late`) : null)
        : got.entity.scanned ? el("p", {}, "No known problems.") : null,
      got.steps.length ? el("ul", { class: "k-list" }, ...got.steps.map(todo)) : null,
      got.moreSteps ? el("p", { class: "k-meta" }, `And ${count(got.moreSteps, "more thing", "more things")} to do`) : null,
      got.entity.canSeeProblems || !open ? null : el("p", { class: "k-meta" }, "You don't have permission to see the problems themselves. Ask an administrator."),
      el("p", { class: "k-meta" }, joined(scanned(got), c.accepted ? `${count(c.accepted, "problem needs", "problems need")} no fix` : "")),
      got.entity.canSeeProblems && (open || c.accepted) ? all : null,
    ];
  }
}

class Problems extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    let page = 1;
    let size = SIZE;
    let asked = 0;
    let typing = 0;
    const list = el("div", { "aria-live": "polite" }, el("p", { class: "k-muted" }, "Loading…"));
    const search = el("input", { type: "search", maxlength: 200, size: 24, placeholder: "CVE, package or file" });
    const level = el("select", {}, el("option", { value: "" }, "Any"), ...LEVELS.map((l) => el("option", { value: l }, STATES[l][0])));
    const status = el("select", {}, el("option", { value: "" }, "To fix"), el("option", { value: "true" }, "Need no fix"));
    const fixable = el("select", {}, el("option", { value: "" }, "Any"), el("option", { value: "yes" }, "Has a fix"), el("option", { value: "no" }, "No fix yet"));
    const base = this.kigumi.basePath.replace(/\/$/, "");
    const accept = (p) => `${base}/?${new URLSearchParams({ problem: p.id, accept: p.key, entity: this.kigumi.entityRef })}`;
    const load = async () => {
      const mine = ++asked;
      try {
        const q = new URLSearchParams({ ref: this.kigumi.entityRef, page, limit: size });
        for (const [k, v] of Object.entries({ q: search.value.trim(), level: level.value, decided: status.value, fix: fixable.value })) if (v) q.set(k, v);
        const got = await get(this.kigumi, `/entity/problems?${q}`);
        if (mine !== asked) return;
        list.replaceChildren(...(got.items.length ? [el("ul", { class: "k-list" }, ...got.items.map((p) => problem(p, { accept, base }))),
          pager({ page, pages: Math.ceil(got.total / size), start: (page - 1) * size, count: got.items.length, total: got.total, size, label: "Pages of problems",
            on: { page: (n) => { page = n; load(); }, size: (n) => { size = n; page = 1; load(); } } })]
          : [el("p", { class: "k-muted" }, q.has("q") || q.has("level") || q.has("fix") ? "Nothing matches these filters." : q.has("decided") ? "Nobody decided that a problem needs no fix." : "No known problems.")]));
      } catch (err) {
        if (mine === asked) list.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load the problems: ${err.message}`));
      }
    };
    const anew = () => { page = 1; load(); };
    for (const s of [level, status, fixable]) s.addEventListener("change", anew);
    search.addEventListener("input", () => { clearTimeout(typing); typing = setTimeout(anew, TYPING); });
    this.replaceChildren(el("div", { class: "k-toolbar k-fields k-small" }, el("label", {}, "Show ", status), el("label", {}, "Level ", level), el("label", {}, "Fix ", fixable), el("label", {}, "Search ", search)), list);
    load();
  }

  disconnectedCallback() { this.#started = false; }
}

if (!customElements.get("security-summary")) customElements.define("security-summary", Summary);
if (!customElements.get("security-problems")) customElements.define("security-problems", Problems);
