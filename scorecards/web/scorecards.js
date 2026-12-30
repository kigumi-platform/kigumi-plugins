// The scorecards of a catalog entity (catalog-entity-ui.v1): a card with
// its level on each and what to fix next, and every check, as a tab or in
// the card's dialog. Plain markup in its own light DOM, drawn with the kit,
// so the page can draw it (kit mode).

import { format, formatDate } from "/_kigumi/ui/time.js";

// scorecard.v1's own event: how an entity does changed or, with a Scorecard
// as subject, how many do. What is shown is asked for again SOON after one,
// and every LIVE_POLL while events arrive, POLL while not, in case one was
// lost or was not to this user.
const CHANGED = "scorecard.result.changed.v1";
const SOON = 1000;
const LIVE_POLL = 5 * 60 * 1000;
const POLL = 60 * 1000;
const FIXES = 3; // named on the card, for each scorecard
const CARDS = 4; // scorecards on it

const STATUS = {
  pass: ["Passes", "k-tone-ok"],
  fail: ["Fails", "k-tone-danger"],
  unknown: ["Unknown", "k-tone-warning"],
  exempt: ["Exempt", "k-tone-info"],
  notApplicable: ["Not applicable", ""],
  upcoming: ["Coming up", "k-tone-info"],
};
// What to look at first.
const ORDER = ["fail", "unknown", "upcoming", "exempt", "pass", "notApplicable"];
const REASONS = { scorecard: "The scorecard changed", entity: "The entity changed", fact: "A fact changed" };

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) e.setAttribute(k, v);
  e.append(...children.filter((c) => c != null && c !== ""));
  return e;
}

const badge = (text, cls = "", title = "") => el("span", { class: `k-badge ${cls}`.trim(), ...(title && { title }) }, text);

// standing is what the entity has on a scorecard, and its colour's class.
function standing(card, r) {
  if (r.state === "notEnoughData") return ["Not enough data", "k-tone-warning"];
  if (r.state === "notApplicable") return ["Not applicable", ""];
  const l = card.levels.find((x) => x.id === r.level);
  return l ? [l.title, `k-color-${l.color}`] : [card.unrated, ""];
}

// headline is the result as a grade on an exam paper: the level, large, and
// beside it the scorecard and how many of the checks that count pass. The
// bar is what the level comes from: the score, or the checks.
function headline(card, r, title, { since = "", next = "" } = {}) {
  const [word, cls] = standing(card, r);
  const count = r.checks.filter((c) => c.status !== "notApplicable" && c.status !== "upcoming");
  const good = count.filter((c) => c.status === "pass" || c.status === "exempt").length;
  const scored = card.method === "score" && r.score != null;
  const passing = `${good} of ${count.length} checks pass`;
  const [now, max] = scored ? [r.score, 100] : [good, count.length];
  return el("div", { class: "k-result" },
    el("span", { class: `k-mark ${cls}`.trim() }, word),
    el("div", {}, title,
      el("p", { class: "k-meta" }, (scored ? `Score ${r.score} of 100 · ${passing}` : passing) + since),
      max ? el("progress", { class: `k-progress ${cls}`.trim(), value: now, max, "aria-label": scored ? "Score" : "Checks that pass" }) : null,
      next ? el("p", { class: "k-meta" }, next) : null));
}

// The checks to fix for the level above, or those not known without one.
function toFix(card, r) {
  const ids = r.next?.checks ?? r.checks.filter((c) => c.status === "fail" || c.status === "unknown").map((c) => c.id);
  return ids.map((id) => [card.checks.find((c) => c.id === id), r.checks.find((c) => c.id === id)]).filter(([c, k]) => c && k);
}

function nextTitle(card, r) {
  const l = card.levels.find((x) => x.id === r.next?.level);
  if (!l) return r.state === "rated" ? "At the highest level. Still to fix" : "To fix";
  if (!r.level) return "To be rated"; // the first level can be an F, nothing to reach for
  return r.next.score != null ? `To reach ${l.title} (score ${r.next.score})` : `To reach ${l.title}`;
}

function value(v) {
  if (v === null) return "none";
  if (typeof v === "boolean") return v ? "yes" : "no";
  if (typeof v === "string" && /^\d{4}-\d\d-\d\dT/.test(v)) return format(v);
  return typeof v === "object" ? JSON.stringify(v) : String(v);
}

function safe(u) {
  try {
    return ["http:", "https:"].includes(new URL(u, "https://x.invalid").protocol);
  } catch {
    return false;
  }
}

class Base extends HTMLElement {
  #started = false;
  #timer = 0;
  #off = null;
  #shown = ""; // the answer drawn

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.#shown = "";
    this.replaceChildren(el("p", { class: "k-muted" }, "Loading…"));
    this.#off = this.kigumi.events?.on?.("*", (e) => {
      if (!e.relist && !(e.type === CHANGED && this.#concerns(String(e.subject).toLowerCase()))) return;
      clearTimeout(this.#timer);
      this.#timer = setTimeout(() => this.#load(), SOON);
    }) ?? null;
    this.#load();
  }

  #concerns(subject) {
    return subject === String(this.kigumi.entityRef).toLowerCase() || subject.startsWith("scorecard.scorecard.kigumi:");
  }

  disconnectedCallback() {
    clearTimeout(this.#timer);
    this.#off?.();
    this.#off = null;
    this.#started = false;
  }

  async get(path) {
    const r = await this.kigumi.fetch(path, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
    return body;
  }

  async #load() {
    clearTimeout(this.#timer);
    try {
      const got = await this.get(`/results?ref=${encodeURIComponent(this.kigumi.entityRef)}`);
      const items = got.items.filter((i) => i.result.state !== "notApplicable");
      const now = JSON.stringify(got);
      if (now === this.#shown) return; // what someone opened stays open
      this.#shown = now;
      if (items.length) this.replaceChildren(...this.draw(items));
      else this.replaceChildren(el("p", { class: "k-muted" }, got.complete ? "No scorecard is for this yet." : "Results are being worked out. Check back in a minute."));
    } catch (err) {
      this.#shown = "";
      const again = el("button", { type: "button", class: "secondary k-small" }, "Try again");
      again.addEventListener("click", () => this.#load());
      this.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load scorecards: ${err.message}`), again);
    } finally {
      clearTimeout(this.#timer);
      if (this.#started) this.#timer = setTimeout(() => this.#load(), this.kigumi.events?.live ? LIVE_POLL : POLL);
    }
  }
}

// toDo is what to fix next, in a line: "To reach Silver: Has docs".
function toDo(card, r) {
  const fix = toFix(card, r);
  if (!fix.length) return "";
  const names = fix.slice(0, FIXES).map(([c, k]) => (k.status === "unknown" ? `${c.title} (unknown)` : c.title)).join(", ");
  return `${nextTitle(card, r)}: ${names}${fix.length > FIXES ? ` and ${fix.length - FIXES} more` : ""}`;
}

// Summary is the card: every scorecard in the same shape, so each reads as
// one of its own, the platform's own first if it has one.
class Summary extends Base {
  draw(items) {
    const more = items.length - CARDS;
    const all = el("button", { type: "button", class: "secondary k-small" }, more > 0 ? `See all checks, and ${more} more ${more === 1 ? "scorecard" : "scorecards"}` : "See all checks");
    all.addEventListener("click", () => this.kigumi.dialog.open({ element: "scorecards-checks", title: "Scorecards", size: "large", data: {} }));
    return [el("ul", { class: "k-list" }, ...items.slice(0, CARDS).map(({ scorecard: card, result: r }) =>
      el("li", {}, headline(card, r, el("strong", {}, card.title), { next: toDo(card, r) })))), all];
  }
}

class Checks extends Base {
  draw(items) {
    return items.map(({ scorecard: card, result: r }) => {
      const rows = [...r.checks].sort((a, b) => ORDER.indexOf(a.status) - ORDER.indexOf(b.status)).map((k) => this.#row(card, k)).filter(Boolean);
      const history = el("details", {}, el("summary", { class: "k-meta" }, "History"));
      history.addEventListener("toggle", () => history.open && this.#history(card, history), { once: true });
      return el("section", { class: "k-card", "aria-label": card.title },
        headline(card, r, el("h2", { class: "k-subhead" }, card.title), { since: ` · Since ${formatDate(r.since)}` }),
        card.description ? el("p", { class: "k-muted" }, card.description) : null,
        el("table", {},
          el("thead", {}, el("tr", {}, el("th", {}, "Check"), el("th", {}, card.method === "score" ? "Weight" : "Level"), el("th", {}, "Result"))),
          el("tbody", {}, ...rows)),
        history);
    });
  }

  #row(card, k) {
    const c = card.checks.find((x) => x.id === k.id);
    if (!c) return null;
    const [word, tone] = STATUS[k.status] ?? [k.status, ""];
    const what = el("td", {}, c.title);
    const say = (text) => what.append(el("br", {}), el("span", { class: "k-meta" }, text));
    if (k.status === "unknown" && k.reason) say(k.reason);
    if (k.status === "fail" || k.status === "unknown" || k.status === "upcoming") say(c.message);
    if (c.url && safe(c.url)) what.append(" ", el("a", { href: c.url, target: "_blank", rel: "noopener noreferrer" }, "Read more"));
    if (k.facts?.length) {
      const dl = el("dl", {});
      for (const f of k.facts) {
        const v = f.sensitive ? "hidden" : value(f.value);
        dl.append(el("dt", {}, el("code", {}, f.name)), el("dd", {},
          f.url && safe(f.url) ? el("a", { href: f.url }, v) : v, " ", el("span", { class: "k-meta" }, `as of ${format(f.observedAt)}`)));
      }
      what.append(el("details", {}, el("summary", { class: "k-meta" }, "Facts"), dl));
    }
    const level = card.levels.find((l) => l.id === c.level);
    const last = card.method === "score" ? String(c.weight) + (level ? `, needed for ${level.title}` : "") : level?.title ?? "Score only";
    return el("tr", {}, what,
      el("td", {}, last),
      el("td", {}, badge(word, tone), k.status === "upcoming" && c.startsOn ? el("span", { class: "k-meta" }, ` from ${c.startsOn}`) : ""));
  }

  async #history(card, into) {
    const p = el("p", { class: "k-muted" }, "Loading…");
    into.append(p);
    try {
      const got = await this.get(`/changes?limit=20&ref=${encodeURIComponent(this.kigumi.entityRef)}&scorecard=${encodeURIComponent(card.ref)}`);
      if (!got.items.length) {
        p.textContent = "No changes yet.";
        return;
      }
      const at = (s) => [badge(...standing(card, s)), card.method !== "score" || s.score == null ? "" : ` ${s.score}`];
      p.replaceWith(el("table", {}, el("tbody", {}, ...got.items.map((c) =>
        el("tr", {}, el("td", {}, format(c.at)), el("td", {}, ...at(c.from), " → ", ...at(c.to)), el("td", {}, REASONS[c.reason] ?? ""))))));
    } catch (err) {
      p.textContent = `Couldn't load the history: ${err.message}`;
    }
  }
}

if (!customElements.get("scorecards-summary")) customElements.define("scorecards-summary", Summary);
if (!customElements.get("scorecards-checks")) customElements.define("scorecards-checks", Checks);
