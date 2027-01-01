// What Dependency-Track knows of a catalog entity's software
// (catalog-entity-ui.v1): a card with how many components break a policy, and
// a tab with each of them, by the version that runs. Plain markup in its own
// light DOM, drawn with the kit, so the page can draw it (kit mode).

import { format } from "/_kigumi/ui/time.js";

// What is shown is asked for again every POLL, and sooner while there is
// nothing to show yet.
const POLL = 60 * 1000;
const AWAY = 10 * 1000;
const SOON = 3 * 1000;
const IN_CARD = 2; // versions

const LEVELS = {
  violation: { title: "Violation", tone: "k-tone-danger" },
  warning: { title: "Warning", tone: "k-tone-warning" },
  info: { title: "Info", tone: "k-tone-info" },
};
const TYPES = { license: "License", security: "Security", operational: "Operational" };

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  e.append(...children.filter((c) => c != null && c !== "" && c !== false));
  return e;
}

const number = (n) => new Intl.NumberFormat().format(n);
const count = (n, one, many) => `${number(n)} ${n === 1 ? one : many}`;
const entityHref = (ref) => `/catalog/${ref.split(":")[0]}/${ref.slice(ref.indexOf(":") + 1)}`;
const nameOf = (ref) => ref.slice(ref.lastIndexOf("/") + 1);
const open = (v, server) => el("a", { href: v.url, target: "_blank", rel: "noopener noreferrer" }, `Open in ${server}`);

// between puts " · " between the parts there are.
const between = (...parts) => parts.filter(Boolean).flatMap((p, i) => (i ? [" · ", p] : [p]));

async function read(kigumi) {
  const r = await kigumi.fetch(`/project?entity=${encodeURIComponent(kigumi.entityRef)}`, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

// badges are how a version stands.
function badges(v) {
  const { violations, warnings } = v.total;
  const badge = (tone, text) => el("span", { class: `k-badge ${tone}` }, text);
  return el("span", { class: "k-badges" },
    violations ? badge("k-tone-danger", count(violations, "policy violation", "policy violations")) : null,
    warnings ? badge("k-tone-warning", count(warnings, "warning", "warnings")) : null,
    violations || warnings ? null : badge("k-tone-ok", "No policy violations"));
}

// where says where a version runs, or why it is shown.
function where(v, self) {
  if (v.because === "latest") return ["Latest version, not deployed yet"];
  if (v.because === "configured") return [];
  const runs = (v.runsIn ?? []).filter((r) => r.entity !== self);
  if (!runs.length) return ["Deployed"];
  return ["Runs in ", ...runs.flatMap((r, i) => [i ? ", " : "", el("a", { href: entityHref(r.entity) }, nameOf(r.environment || r.entity))])];
}

const place = (v, self) => {
  const parts = where(v, self);
  return parts.length ? el("span", {}, ...parts) : null;
};

const titled = (v) => (v.version ? `Version ${v.version}` : "No version");

// without is what there is to say of a version without a result.
function without(v, server) {
  if (!v.found) return el("p", { class: "k-muted" }, `${server} doesn't have this version. Upload its SBOM in the build.`);
  return el("p", { class: "k-muted" }, "This version has no SBOM. Upload it in the build. ", open(v, server));
}

function figures(v) {
  const s = v.vulnerabilities;
  const all = [
    ["Components", number(v.components ?? 0)],
    ["Out of date", number(v.outdated ?? 0)],
    s && ["Critical", number(s.critical)],
    s && ["High", number(s.high)],
  ].filter(Boolean);
  return el("dl", { class: "k-figures" }, ...all.map(([title, n]) => el("div", {}, el("dt", {}, title), el("dd", {}, n))));
}

const updated = (v) => `SBOM uploaded ${format(v.uploadedAt)}`;

class Project extends HTMLElement {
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
      if (got.state === "unavailable") wait = AWAY;
      const now = JSON.stringify({ ...got, readAt: "" });
      if (now === this.#shown) return;
      this.#shown = now;
      this.replaceChildren(...(got.state === "known" ? this.draw(got) : [el("p", { class: got.state === "unavailable" ? "k-banner k-tone-warning" : "k-muted" }, got.message)]));
    } catch (err) {
      this.#shown = "";
      const again = el("button", { type: "button", class: "secondary k-small" }, "Try again");
      again.addEventListener("click", () => this.#load());
      this.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load the policy violations: ${err.message}`), again);
    } finally {
      clearTimeout(this.#timer);
      if (this.#started) this.#timer = setTimeout(() => this.#load(), wait);
    }
  }
}

const contents = (v) => {
  const s = v.vulnerabilities;
  return [
    count(v.components ?? 0, "component", "components"),
    v.outdated ? `${number(v.outdated)} out of date` : "",
    s?.critical ? count(s.critical, "critical vulnerability", "critical vulnerabilities") : "",
    s?.high ? count(s.high, "high vulnerability", "high vulnerabilities") : "",
  ];
};

class Summary extends Project {
  draw(got) {
    const all = got.versions;
    const line = (v) => el("li", {},
      el("div", { class: "k-title" }, el("strong", {}, titled(v)), v.uploadedAt ? badges(v) : null),
      el("p", { class: "k-meta" }, ...between(place(v, this.kigumi.entityRef), ...(v.uploadedAt ? contents(v) : [])),
        ...(v.uploadedAt ? [el("br"), ...between(updated(v), open(v, got.server))] : [])),
      v.uploadedAt ? null : without(v, got.server));
    return [
      el("ul", { class: "k-list" }, ...all.slice(0, IN_CARD).map(line)),
      all.length > IN_CARD ? el("p", { class: "k-meta" }, `And ${count(all.length - IN_CARD, "more version", "more versions")}`) : null,
    ].filter(Boolean);
  }
}

class Details extends Project {
  draw(got) {
    return got.versions.flatMap((v) => {
      const head = [el("h3", {}, titled(v)), el("p", { class: "k-meta" }, ...between(place(v, this.kigumi.entityRef), v.uploadedAt && updated(v)))];
      if (!v.uploadedAt) return [...head, without(v, got.server)];
      const list = v.violations ?? [];
      const more = v.total.violations + v.total.warnings + v.total.infos - list.length;
      return [
        ...head,
        el("p", { class: "k-toolbar" }, badges(v), open(v, got.server)),
        figures(v),
        v.analyzing ? el("p", { class: "k-meta" }, "This SBOM is still being analyzed.") : null,
        list.length ? table(list) : null,
        more > 0 ? el("p", { class: "k-meta" }, `${number(more)} more in ${got.server}`) : null,
      ].filter(Boolean);
    });
  }
}

function table(list) {
  const none = () => el("span", { class: "k-muted" }, "–");
  return el("div", { class: "k-scroll" }, el("table", { class: "k-middle" },
    el("thead", {}, el("tr", {}, ...["Component", "License", "Policy", "Type", "Result"].map((t) => el("th", { scope: "col" }, t)))),
    el("tbody", {}, ...list.map((x) => el("tr", {},
      el("th", { scope: "row" }, x.version ? `${x.component} ${x.version}` : x.component),
      el("td", {}, x.license || none()),
      el("td", {}, x.policy),
      el("td", {}, TYPES[x.type] ?? x.type),
      el("td", {}, el("span", { class: `k-badge ${LEVELS[x.level].tone}` }, LEVELS[x.level].title)))))));
}

if (!customElements.get("dependencytrack-summary")) customElements.define("dependencytrack-summary", Summary);
if (!customElements.get("dependencytrack-policies")) customElements.define("dependencytrack-policies", Details);
