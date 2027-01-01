// The code quality of a catalog entity (catalog-entity-ui.v1): a card with
// its quality gate, and a tab with each measure of new code and of all.
// Plain markup in its own light DOM, drawn with the kit, so the page can draw
// it (kit mode).

import { format, formatDate } from "/_kigumi/ui/time.js";

// What is shown is asked for again every POLL, and sooner while it is read
// for the first time.
const POLL = 60 * 1000;
const SOON = 3 * 1000;
const IN_CARD = 3; // failed conditions

const RATINGS = { A: "k-color-green", B: "k-color-lime", C: "k-color-yellow", D: "k-color-orange", E: "k-color-red" };

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  e.append(...children.filter((c) => c != null && c !== "" && c !== false));
  return e;
}

const number = (n) => new Intl.NumberFormat().format(n);
const percent = (n) => new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 }).format(n / 100);
const count = (n, one, many) => `${number(n)} ${n === 1 ? one : many}`;
const joined = (...parts) => parts.filter(Boolean).join(" · ");
const letter = (n) => "ABCDE"[Math.round(n) - 1] ?? number(n);

function duration(minutes) {
  const h = Math.floor(minutes / 60);
  return [h ? `${number(h)} h` : "", minutes % 60 || !h ? `${minutes % 60} min` : ""].filter(Boolean).join(" ");
}

const AS = { PERCENT: percent, RATING: letter, WORK_DUR: duration };
const value = (c, n) => (AS[c.type] ?? number)(n);

// needs is what a condition asks for. A is the best rating, so a limit on
// one is the worst it can be.
function needs(c) {
  if (c.type === "RATING") return c.limit <= 1 ? "must be A" : `must be ${letter(c.limit)} or better`;
  if (c.atLeast) return `must be at least ${value(c, c.limit)}`;
  return c.limit === 0 ? "must be 0" : `can be at most ${value(c, c.limit)}`;
}

const conditions = (list) => el("ul", { class: "k-lines" }, ...list.map(condition));
const condition = (c) => el("li", {}, el("strong", {}, `${c.name}: `), c.value == null ? "not measured" : value(c, c.value), `, ${needs(c)}`);

const rating = (r) => (r ? el("span", { class: `k-badge ${RATINGS[r]}` }, r) : null);

function gateBadge(gate) {
  if (!gate) return el("span", { class: "k-badge k-color-gray" }, "No quality gate");
  return el("span", { class: `k-badge ${gate.passed ? "k-tone-ok" : "k-tone-danger"}` }, gate.passed ? "Quality gate passed" : "Quality gate failed");
}

const failed = (gate) => (gate?.conditions ?? []).filter((c) => !c.passed);
const open = (p) => el("a", { href: p.url, target: "_blank", rel: "noopener noreferrer" }, `Open in ${p.server}`);

async function read(kigumi) {
  const r = await kigumi.fetch(`/quality?entity=${encodeURIComponent(kigumi.entityRef)}`, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

// without is what there is to say when nothing was measured.
function without(got) {
  if (got.state === "notAnalyzed") return [el("p", { class: "k-muted" }, "Its code wasn't analyzed yet. Run the scanner in CI."), el("p", { class: "k-meta" }, open(got.project))];
  return [el("p", { class: got.state === "unavailable" ? "k-banner k-tone-warning" : "k-muted" }, got.message)];
}

class Quality extends HTMLElement {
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
    let wait = POLL;
    try {
      const got = await read(this.kigumi);
      if (got.state === "pending") wait = SOON;
      const now = JSON.stringify({ ...got, readAt: "" });
      if (now === this.#shown) return;
      this.#shown = now;
      this.replaceChildren(...(got.state === "measured" ? this.draw(got) : without(got)).filter(Boolean));
    } catch (err) {
      this.#shown = "";
      const again = el("button", { type: "button", class: "secondary k-small" }, "Try again");
      again.addEventListener("click", () => this.#load());
      this.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load the code quality: ${err.message}`), again);
    } finally {
      clearTimeout(this.#timer);
      if (this.#started) this.#timer = setTimeout(() => this.#load(), wait);
    }
  }
}

class Summary extends Quality {
  draw(got) {
    const bad = failed(got.gate);
    const measures = [
      ["Coverage", got.coverage?.overall == null ? null : percent(got.coverage.overall)],
      ["Duplication", got.duplication?.overall == null ? null : percent(got.duplication.overall)],
      ["Security", rating(got.security?.rating)],
      ["Reliability", rating(got.reliability?.rating)],
      ["Maintainability", rating(got.maintainability?.rating)],
    ].filter(([, v]) => v != null);
    return [
      el("p", {}, gateBadge(got.gate)),
      bad.length ? conditions(bad.slice(0, IN_CARD)) : null,
      bad.length > IN_CARD ? el("p", { class: "k-meta" }, `And ${count(bad.length - IN_CARD, "more condition", "more conditions")}`) : null,
      measures.length ? el("dl", { class: "k-figures" }, ...measures.map(([title, v]) => el("div", {}, el("dt", {}, title), el("dd", {}, v)))) : null,
      el("p", { class: "k-meta" }, `Analyzed ${format(got.analyzedAt)} · `, open(got.project)),
    ];
  }
}

class Details extends Quality {
  draw(got) {
    const gate = got.gate;
    const bad = failed(gate);
    const none = () => el("span", { class: "k-muted" }, "–");
    const row = (title, n, all) => el("tr", {}, el("th", { scope: "row" }, title), el("td", {}, n ?? none()), el("td", {}, all ?? none()));
    const plain = (title, pair, as) => (pair ? row(title, pair.new == null ? null : as(pair.new), pair.overall == null ? null : as(pair.overall)) : null);
    const one = (r, n) => (r || n != null ? el("span", { class: "k-badges" }, rating(r), n == null ? "" : count(n, "problem", "problems")) : null);
    const rated = (title, r) => (r ? row(title, one(r.newRating, r.issues.new), one(r.rating, r.issues.overall)) : null);
    return [
      el("p", { class: "k-toolbar" }, gateBadge(gate), open(got.project)),
      el("p", { class: "k-meta" }, joined(`Analyzed ${format(got.analyzedAt)}`, got.project.version ? `Version ${got.project.version}` : "", got.newSince ? `New code since ${formatDate(got.newSince)}` : "")),
      bad.length ? el("h3", {}, "What failed") : null,
      bad.length ? conditions(bad) : null,
      gate?.fewLines ? el("p", { class: "k-meta" }, "Little code is new, so its coverage and duplication don't count for the quality gate yet.") : null,
      el("div", { class: "k-scroll" }, el("table", { class: "k-middle" },
        el("thead", {}, el("tr", {}, el("th", { scope: "col" }, "Measure"), el("th", { scope: "col" }, "New code"), el("th", { scope: "col" }, "All code"))),
        el("tbody", {},
          plain("Coverage", got.coverage, percent),
          plain("Duplication", got.duplication, percent),
          rated("Reliability", got.reliability),
          rated("Maintainability", got.maintainability),
          rated("Security", got.security),
          plain("Lines of code", got.lines, number)))),
    ];
  }
}

if (!customElements.get("sonarqube-summary")) customElements.define("sonarqube-summary", Summary);
if (!customElements.get("sonarqube-quality")) customElements.define("sonarqube-quality", Details);
