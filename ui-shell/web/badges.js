// badge.v1 badges beside links: a count or a short word from a provider
// plugin, such as beside a sidebar entry (about the user) or an entity
// page's tab (about the entity). Each link names its badge as
// data-badge="plugin/id", and one that stands alone, such as beside an
// entity's title, has data-badge-subject too: its badge has the icon of its
// subject, or else names it, "Security: Fix now". Badges are asked for after
// the page is drawn, each provider once, and one that fails or takes over
// TIMEOUT shows none, so a badge never holds up a page. They are asked again soon after an event
// about their subject (which badge.changed.v1 is too) and after a relist;
// and every POLL_LIVE while events arrive, POLL while not.

export const TIMEOUT = 1000;
export const SOON = 1000;
export const POLL = 60000;
export const POLL_LIVE = 300000;
export const TONES = ["neutral", "info", "ok", "warning", "danger"];
export const COLORS = ["gray", "red", "orange", "yellow", "lime", "green", "teal", "blue", "purple", "pink", "bronze", "silver", "gold"];
const MAX_TEXT = 16;
const MAX_SUBJECT = 24;
const MAX_LABEL = 200;
const SVG = "http://www.w3.org/2000/svg";

const short = (s, max) => typeof s === "string" && s !== "" && [...s].length <= max && !/[\x00-\x1f<>]/.test(s);

// ref is a badge's plugin/id when well formed, else null.
export function ref(s) {
  return typeof s === "string" && /^[a-z0-9][a-z0-9-]*\/[a-z][a-z0-9-]{0,31}$/.test(s) ? s : null;
}

// view is what a badge shows: its count, more than 99 as 99+, or its text,
// with its subject's icon when alone, or else its subject; its tone; and its
// label after its subject, "Security: 1 problem to fix now". null for a
// malformed one, which shows nothing.
export function view(b, alone = false) {
  if (!b || typeof b !== "object" || typeof b.label !== "string" || !b.label) return null;
  let shown;
  if (Number.isInteger(b.count) && b.count > 0) shown = b.count > 99 ? "99+" : String(b.count);
  else if (short(b.text, MAX_TEXT)) shown = b.text;
  else return null;
  const icon = alone && typeof b.icon === "string" && /^[a-z][a-z-]{0,31}$/.test(b.icon) ? b.icon : "";
  const about = short(b.subject, MAX_SUBJECT) ? `${b.subject}: ` : "";
  if (alone && !icon) shown = about + shown;
  const v = { shown, tone: TONES.includes(b.tone) ? b.tone : "neutral", label: about + b.label.slice(0, MAX_LABEL) };
  if (COLORS.includes(b.color)) v.color = b.color;
  if (icon) v.icon = icon;
  return v;
}

// element draws a badge in doc: a span of classes "k-badge k-tone-<tone>",
// or "k-badge k-color-<color>" when it has a color,
// the label its tooltip and, after the shown text, read out
// to screen readers.
export function element(b, doc = document, alone = false) {
  const v = view(b, alone);
  if (!v) return null;
  const span = (cls, text) => {
    const el = doc.createElement("span");
    if (cls) el.className = cls;
    el.textContent = text;
    return el;
  };
  const el = span(v.color ? `k-badge k-color-${v.color}` : `k-badge k-tone-${v.tone}`, "");
  el.title = v.label;
  el.dataset.kBadge = "";
  const shown = span("", v.shown);
  shown.setAttribute("aria-hidden", "true");
  if (v.icon) {
    const svg = doc.createElementNS(SVG, "svg");
    const use = doc.createElementNS(SVG, "use");
    use.setAttribute("href", `/_kigumi/ui/icons.svg#i-${v.icon}`);
    svg.setAttribute("aria-hidden", "true");
    svg.append(use);
    el.append(svg);
  }
  el.append(shown, span("k-sr", ", " + v.label));
  return el;
}

// fetchBadges answers a provider's badges about entity, or the user's for
// none: {id: badge}, {} when it fails or is slow.
export async function fetchBadges(plugin, entity, timeout = TIMEOUT) {
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), timeout);
  try {
    const q = entity ? "?entity=" + encodeURIComponent(entity) : "";
    const res = await fetch(`/api/_cap/badge.v1@${encodeURIComponent(plugin)}/badges${q}`,
      { credentials: "same-origin", headers: { Accept: "application/json" }, signal: ctl.signal });
    if (!res.ok) return {};
    const body = await res.json();
    return body?.items && typeof body.items === "object" && !Array.isArray(body.items) ? body.items : {};
  } catch {
    return {};
  } finally {
    clearTimeout(timer);
  }
}

// groups maps each provider to its links in root: [[plugin, [[link, id]]]].
export function groups(root) {
  const by = new Map();
  for (const a of root.querySelectorAll("[data-badge]")) {
    const r = ref(a.dataset.badge);
    if (!r) continue;
    const [plugin, id] = r.split("/");
    if (!by.has(plugin)) by.set(plugin, []);
    by.get(plugin).push([a, id]);
  }
  return [...by];
}

// Badges keeps the badges of root's links, about subject: an entity's ref,
// or the user's for global badges (entity false). events is the shell's
// live events ({on, live}), or null.
export class Badges {
  #root = null;
  #subject = "";
  #entity = false;
  #events = null;
  #off = null;
  #soon = 0;
  #timer = 0;
  #gen = 0;

  constructor(events) {
    this.#events = events ?? null;
  }

  // show asks for the badges of root's links, about subject.
  show(root, subject, entity = false) {
    this.#root = root;
    this.#subject = String(subject ?? "").toLowerCase();
    this.#entity = entity;
    this.#listen();
    return this.refresh();
  }

  // refresh asks every provider again.
  async refresh() {
    const root = this.#root;
    if (!root) return;
    const gen = ++this.#gen;
    const entity = this.#entity ? this.#subject : null;
    if (this.#entity && !entity) return;
    await Promise.all(groups(root).map(async ([plugin, links]) => {
      const items = await fetchBadges(plugin, entity);
      if (gen !== this.#gen) return; // an older answer than one shown
      for (const [a, id] of links) {
        for (const old of a.querySelectorAll("[data-k-badge]")) old.remove();
        const el = element(Object.hasOwn(items, id) ? items[id] : null, a.ownerDocument, a.dataset.badgeSubject !== undefined);
        if (el) a.append(el);
      }
    }));
    if (gen === this.#gen) this.#schedule();
  }

  stop() {
    this.#off?.();
    this.#off = null;
    clearTimeout(this.#soon);
    clearTimeout(this.#timer);
    this.#root = null;
  }

  #schedule() {
    clearTimeout(this.#timer);
    this.#timer = setTimeout(() => this.refresh(), this.#events?.live ? POLL_LIVE : POLL);
  }

  #listen() {
    if (this.#off || !this.#events) return;
    this.#off = this.#events.on("*", (ev) => {
      if (!ev?.relist && (!this.#subject || String(ev?.subject ?? "").toLowerCase() !== this.#subject)) return;
      clearTimeout(this.#soon);
      this.#soon = setTimeout(() => this.refresh(), SOON);
    });
  }
}
