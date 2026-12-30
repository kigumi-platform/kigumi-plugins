// How long the software of a catalog entity is supported
// (catalog-entity-ui.v1): a card with what to act on first, and a dialog with
// everything. Plain markup in its own light DOM, drawn with the kit, so the
// page can draw it (kit mode).

import { pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";
import { badge, company, count, el, number, title, when } from "./states.js";

// What is shown is asked for again every POLL.
const POLL = 60 * 1000;
const LINES = 4; // on the card
const TYPING = 300;

const LEFT_OUT = {
  helper: "A small tool inside the image",
  library: "A library of another program",
  category: "This kind of software doesn't count",
  config: "Your company doesn't count it",
  rule: "Your company doesn't count it",
};

const places = (names) => (names.length ? `In ${names.join(", ")}` : "");
const joined = (...parts) => parts.filter(Boolean).join(" · ");
const act = (i) => ["ended", "endingSoon"].includes(i.state) || (i.company && i.vendorEnded);

async function get(kigumi, path) {
  const r = await kigumi.fetch(path, { headers: { Accept: "application/json" } });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
  return body;
}

function line(i) {
  return el("li", {}, el("div", { class: "k-title" }, el("strong", {}, title(i, true)), badge(i.state)),
    el("p", { class: "k-meta" }, joined(when(i), act(i) && i.moveTo ? `Move to ${i.moveTo}` : "", places(i.environments))), company(i));
}

// from says what the answer was read from.
function from(got) {
  const known = [...got.images, ...got.reported].filter((i) => i.known);
  if (!known.length) return "";
  const parts = known.reduce((n, i) => n + i.parts, 0);
  const dated = known.reduce((n, i) => n + i.dated, 0);
  if (dated === parts) return parts === 1 ? "It has a support date." : `All ${count(parts, "piece", "pieces")} of software found have a support date.`;
  return `${number(dated)} of the ${count(parts, "piece", "pieces")} of software found ${dated === 1 ? "has" : "have"} a support date.`;
}

class Base extends HTMLElement {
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
      this.replaceChildren(...this.draw(got).filter(Boolean));
    } catch (err) {
      this.#shown = "";
      const again = el("button", { type: "button", class: "secondary k-small" }, "Try again");
      again.addEventListener("click", () => this.#load());
      this.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load software support: ${err.message}`), again);
    } finally {
      clearTimeout(this.#timer);
      if (this.#started) this.#timer = setTimeout(() => this.#load(), POLL);
    }
  }
}

const notes = (got) => [
  got.known ? null : el("p", { class: "k-banner k-tone-warning" }, `Not all of its software is known. ${got.message}`),
  got.running || !got.images.length ? null : el("p", { class: "k-meta" }, "This is the newest image in its registry. No deployment of it is known."),
];

class Summary extends Base {
  draw(got) {
    const items = got.items.filter((i) => !i.leftOut);
    const more = items.length - LINES;
    const all = el("button", { type: "button", class: "secondary k-small" }, more > 0 ? `See all software, with ${number(more)} more here` : "See all software");
    all.addEventListener("click", () => this.kigumi.dialog.open({ element: "end-of-life-software", title: "End of life", size: "large", data: {} }));
    return [
      ...notes(got),
      items.length ? el("ul", { class: "k-list" }, ...items.slice(0, LINES).map(line)) : got.known ? el("p", { class: "k-muted" }, "Nothing found has a support date.") : null,
      el("p", { class: "k-meta" }, from(got)),
      got.images.length || got.reported.length ? all : null,
    ];
  }
}

// sender tells who sent a list that no plugin read itself.
const sender = (i) => i.sentBy ? `Sent by ${i.sentBy.split("/").pop()}` : "";

class Software extends Base {
  draw(got) {
    const rows = got.items.map((i) => el("tr", {},
      el("td", {}, title(i, true), i.environments.length ? el("br") : "", i.environments.length ? el("span", { class: "k-meta" }, places(i.environments)) : ""),
      el("td", {}, badge(i.state)),
      el("td", {}, when(i), i.company ? el("br") : "", company(i), i.leftOut ? el("br") : "", i.leftOut ? el("span", { class: "k-meta" }, `Doesn't count: ${LEFT_OUT[i.leftOut] ?? i.leftOut}`) : ""),
      el("td", {}, i.moveTo ?? "")));
    return [
      ...notes(got),
      rows.length ? el("section", {}, el("h2", { class: "k-subhead" }, "With a support date"), el("table", {},
        el("thead", {}, el("tr", {}, el("th", {}, "Software"), el("th", {}, "Status"), el("th", {}, "Support"), el("th", {}, "Move to"))), el("tbody", {}, ...rows))) : null,
      this.#images(got),
      this.#reported(got),
      got.canListSoftware && got.images.some((i) => i.known) ? this.#everything(got.images.filter((i) => i.known)) : null,
    ];
  }

  #images(got) {
    if (!got.images.length) return null;
    return el("section", {}, el("h2", { class: "k-subhead" }, "Images"), el("ul", { class: "k-list" }, ...got.images.map((i) =>
      el("li", {}, el("code", {}, i.image), el("p", { class: "k-meta" }, i.known
        ? joined(places(i.environments), `${count(i.parts, "piece", "pieces")} of software`, `${i.method === "sbom" ? "SBOM" : "Read"} from ${format(i.observedAt)}${i.tool ? ` by ${i.tool}` : ""}`, sender(i))
        : joined(places(i.environments), i.message))))));
  }

  // reported is what a tool tells of what runs, where there is no image.
  #reported(got) {
    if (!got.reported.length) return null;
    return el("section", {}, el("h2", { class: "k-subhead" }, "Where this is from"), el("ul", { class: "k-list" }, ...got.reported.map((r) =>
      el("li", {}, r.known ? `${r.method === "metrics" ? "Metrics" : "Software list"}${r.tool ? ` from ${r.tool}` : ""}` : r.message, el("p", { class: "k-meta" }, r.known
        ? joined(places(r.environments), r.method === "metrics" ? count(r.parts, "version", "versions") : `${count(r.parts, "piece", "pieces")} of software`, `${r.method === "metrics" ? "Read" : "Made"} ${format(r.observedAt)}`, sender(r))
        : places(r.environments))))));
  }

  // everything is all the software in one image, page by page.
  #everything(images) {
    let page = 1;
    let size = 25;
    let asked = 0;
    let typing = 0;
    const list = el("div", { "aria-live": "polite" });
    const search = el("input", { type: "search", maxlength: 200, size: 24, placeholder: "Name, version or type" });
    const pick = el("select", {}, ...images.map((i) => el("option", { value: i.digest }, i.image)));
    const load = async () => {
      const mine = ++asked;
      try {
        const q = new URLSearchParams({ ref: this.kigumi.entityRef, digest: pick.value, q: search.value.trim(), page, limit: size });
        const got = await get(this.kigumi, `/software?${q}`);
        if (mine !== asked) return;
        list.replaceChildren(...(got.items.length ? [el("table", {},
          el("thead", {}, el("tr", {}, el("th", {}, "Name"), el("th", {}, "Version"), el("th", {}, "Type"))),
          el("tbody", {}, ...got.items.map((p) => el("tr", {},
            el("td", {}, p.name, p.locations?.length ? el("br") : "", p.locations?.length ? el("span", { class: "k-meta" }, p.locations[0] + (p.locations.length > 1 ? ` and ${p.locations.length - 1} more` : "")) : ""),
            el("td", {}, p.version ?? ""), el("td", {}, p.type ?? ""))))),
        pager({ page, pages: Math.ceil(got.total / size), start: (page - 1) * size, count: got.items.length, total: got.total, size, label: "Pages of software",
          on: { page: (n) => { page = n; load(); }, size: (n) => { size = n; page = 1; load(); } } }),
        got.truncated ? el("p", { class: "k-meta" }, "The image has more software than is listed here.") : ""]
          : [el("p", { class: "k-muted" }, "Nothing matches.")]));
      } catch (err) {
        if (mine === asked) list.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load the software: ${err.message}`));
      }
    };
    const anew = () => { page = 1; load(); };
    pick.addEventListener("change", anew);
    search.addEventListener("input", () => { clearTimeout(typing); typing = setTimeout(anew, TYPING); });
    load();
    return el("section", {}, el("h2", { class: "k-subhead" }, "All software"),
      el("div", { class: "k-toolbar k-small" }, images.length > 1 ? el("label", {}, "Image ", pick) : null, el("label", {}, "Search ", search)), list);
  }
}

if (!customElements.get("end-of-life-summary")) customElements.define("end-of-life-summary", Summary);
if (!customElements.get("end-of-life-software")) customElements.define("end-of-life-software", Software);
