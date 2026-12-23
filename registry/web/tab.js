// The Tags and Images tabs (catalog-entity-ui.v1), read from the registry
// through the plugin's own API as the signed-in user:
//
// - on an oci Repository's page, its tags;
// - on the page of an entity with oci Repositories (spec.repositories),
//   such as a component and the images it ships as, each one's tags.
//
// A tag is whatever its manifest is: an image, an index of images for
// several platforms, a Helm chart or another artifact. The plugin checks
// every read against the Repository; the page only says which. Plain
// markup in their own light DOM, drawn with the kit (kit mode).

import { pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";

const PAGE = 25;

const KINDS = {
  image: { label: "Image", tone: "k-tone-info" },
  index: { label: "Multi-platform", tone: "k-tone-info" },
  helm: { label: "Helm chart", tone: "k-tone-ok" },
  artifact: { label: "Artifact", tone: "" },
};

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

function icon(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("width", "14");
  svg.setAttribute("height", "14");
  const use = document.createElementNS(ns, "use");
  use.setAttribute("href", `/_kigumi/ui/icons.svg#i-${name}`);
  svg.append(use);
  return svg;
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

function ago(d) {
  const secs = Math.round((d.getTime() - Date.now()) / 1000);
  for (const [unit, size] of [["year", 31536000], ["month", 2592000], ["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (Math.abs(secs) >= size) return relative.format(Math.round(secs / size), unit);
  }
  return relative.format(secs, "second");
}

function when(s) {
  const d = s ? new Date(s) : null;
  if (!d || Number.isNaN(d.getTime())) return el("span", "—", { class: "k-muted" });
  return el("time", ago(d), { datetime: d.toISOString(), title: format(d) });
}

function bytes(n) {
  if (!n) return "—";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n.toFixed(n < 10 && i ? 1 : 0)} ${units[i]}`;
}

// copy is a small button the shell copies text with, on the page and in
// an entity tab's frame.
function copy(text, label) {
  const b = el("button", null, { type: "button", class: "secondary k-small", "data-k-copy-text": text, title: `Copy ${text}`, "aria-label": label });
  b.append(icon("copy"));
  return b;
}

// problem is what to tell the user about an answer that failed.
function problem(status, body) {
  const code = body?.error?.code;
  if (status === 403) return "You don't have permission to see this repository's tags. Ask its owners for access.";
  if (code === "no_registry") return "This repository's registry isn't set up in kigumi, so its tags can't be shown. Ask an administrator.";
  if (status === 404) return "The registry doesn't have this repository, or kigumi's credential can't see it. Check its URL.";
  if (code === "registry_error") return `Couldn't load tags: ${body.error.message}.`;
  if (status === 429) return "The registry is busy. Try again in a minute.";
  if (status >= 500) return "Couldn't load tags: the registry can't be reached right now. Try again.";
  return `Couldn't load tags: ${body?.error?.message ?? `HTTP ${status}`}. Try again.`;
}

function thead(...names) {
  const head = el("thead");
  const tr = el("tr");
  for (const h of names) tr.append(el("th", h, { scope: "col" }));
  head.append(tr);
  return head;
}

// what says what a tag is: its kind, and its platforms, chart version or
// artifact type.
function what(t) {
  const td = el("td");
  const k = KINDS[t.kind] ?? KINDS.artifact;
  td.append(el("span", k.label, { class: `k-badge ${k.tone}`.trim() }));
  if (t.signed) td.append(" ", el("span", "signed", { class: "k-badge k-tone-ok", title: "A signature is tagged for its digest" }));
  if (t.attested) td.append(" ", el("span", "attested", { class: "k-badge", title: "An attestation is tagged for its digest" }));
  if (t.sbom) td.append(" ", el("span", "SBOM", { class: "k-badge", title: "An SBOM is tagged for its digest" }));
  const detail = [];
  if (t.chart) detail.push([t.chart.name, t.chart.version].filter(Boolean).join(" "), t.chart.appVersion ? `app ${t.chart.appVersion}` : "");
  else if (t.platforms?.length) detail.push(t.platforms.join(", "));
  else if (t.kind === "artifact" && t.artifactType) detail.push(t.artifactType);
  const text = detail.filter(Boolean).join(" · ");
  if (text) td.append(el("div", text, { class: "k-muted k-small" }));
  return td;
}

function tagTable(items, image) {
  const table = el("table", null, { class: "k-middle" });
  table.append(thead("Tag", "What", "Digest", "Size", "Created"));
  const tbody = el("tbody");
  for (const t of items) {
    const name = el("td");
    name.append(el("code", t.name), " ", copy(`${image}:${t.name}`, `Copy ${image}:${t.name}`));
    const digest = el("td", null, { class: "k-small" });
    if (t.digest) {
      digest.append(el("code", t.digest.replace(/^sha256:/, "").slice(0, 12), { title: t.digest }), " ",
        copy(`${image}@${t.digest}`, `Copy ${image} by digest`));
    } else {
      digest.append(el("span", "—", { class: "k-muted" }));
    }
    const created = el("td");
    created.append(when(t.created));
    const tr = el("tr");
    tr.append(name, what(t), digest, el("td", bytes(t.size), { class: "k-small" }), created);
    tbody.append(tr);
  }
  table.append(tbody);
  return table;
}

// List is one Repository's tags, page by page, drawn into box. The API
// answers the total and takes an offset as its cursor, so any page can be
// asked for.
class List {
  page = 1;

  constructor(kigumi, box, ref, query) {
    Object.assign(this, { kigumi, box, ref, query });
  }

  // load draws page p (the one shown, by default) and answers when it was
  // read from the registry.
  async load(p) {
    if (p) this.page = p;
    const q = { ref: this.ref, ...this.query() };
    if (!this.box.childElementCount) this.box.replaceChildren(el("p", "Loading…", { class: "k-muted", role: "status" }));
    const params = new URLSearchParams({ ...q, limit: String(PAGE) });
    if (this.page > 1) params.set("cursor", String((this.page - 1) * PAGE));
    let r, body;
    try {
      r = await this.kigumi.fetch(`/tags?${params}`, { headers: { Accept: "application/json" } });
      body = await r.json().catch(() => ({}));
    } catch (err) {
      this.box.replaceChildren(el("p", `Couldn't load tags: ${err.message}. Try again.`, { class: "k-error", role: "alert" }));
      return "";
    }
    if (!r.ok) {
      if (r.status === 400 && body?.error?.code === "bad_cursor" && this.page > 1) return this.load(1);
      this.box.replaceChildren(el("p", problem(r.status, body), { class: r.status === 403 ? "k-muted" : "k-error", role: "alert" }));
      return "";
    }
    const items = body.items ?? [];
    const total = body.total ?? items.length;
    const pages = Math.max(1, Math.ceil(total / PAGE));
    if (!items.length && this.page > pages) return this.load(pages); // fewer tags than when paged
    const parts = [];
    if (body.image) {
      const pull = el("p", null, { class: "k-muted k-small" });
      pull.append(`${body.registryTitle ? `${body.registryTitle} · ` : ""}`, el("code", body.image), " ", copy(body.image, `Copy ${body.image}`));
      parts.push(pull);
    }
    parts.push(items.length ? tagTable(items, body.image) : el("p", this.query().q ? "No tags match." : "No tags yet.", { class: "k-muted" }));
    if (body.truncated) parts.push(el("p", "Showing the first 1000 tags the registry lists.", { class: "k-muted k-small" }));
    if (pages > 1) {
      parts.push(pager({
        page: this.page, pages, start: (this.page - 1) * PAGE, count: items.length, total, label: "Pages of tags",
        on: {
          page: async (n) => {
            await this.load(n);
            // Back to the new page's top: the pager is below the list. (The
            // tab draws in a frame; the page does the scrolling.)
            this.box.scrollIntoView({ block: "start" });
          },
        },
      }));
    }
    this.box.replaceChildren(...parts);
    return body.updatedAt ?? "";
  }
}

class Tags extends HTMLElement {
  #started = false;
  #timer = 0;
  lists = [];
  q = "";
  bar = el("div", null, { class: "k-toolbar" });

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.setup();
  }

  disconnectedCallback() {
    this.#started = false;
  }

  async setup() {
    const ref = this.kigumi.entityRef;
    if (ref.startsWith("repository:")) {
      const box = el("div");
      this.lists = [new List(this.kigumi, box, ref, () => (this.q ? { q: this.q } : {}))];
      this.replaceChildren(this.bar, box);
      return this.refresh();
    }
    this.replaceChildren(el("p", "Loading…", { class: "k-muted", role: "status" }));
    let images = [];
    try {
      const r = await this.kigumi.fetch(`/images?${new URLSearchParams({ entity: ref })}`, { headers: { Accept: "application/json" } });
      const body = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
      images = body.items ?? [];
    } catch (err) {
      this.replaceChildren(el("p", `Couldn't load images: ${err.message}. Try again.`, { class: "k-error", role: "alert" }));
      return;
    }
    if (!images.length) {
      this.replaceChildren(el("p", "This entity doesn't name an image repository you can see.", { class: "k-muted" }));
      return;
    }
    const parts = [this.bar];
    for (const img of images) {
      const box = el("div");
      const head = el("h2", null, { class: "k-subhead" });
      const name = img.title || img.ref.slice(img.ref.indexOf("/") + 1);
      const href = this.kigumi.entityPath?.(img.ref);
      const link = el("kigumi-entity-ref", null, { ref: img.ref });
      link.append(href ? el("a", name, { href }) : name);
      head.append(link);
      const section = el("section");
      section.append(head, box);
      parts.push(section);
      this.lists.push(new List(this.kigumi, box, img.ref, () => (this.q ? { q: this.q } : {})));
    }
    this.replaceChildren(...parts);
    return this.refresh();
  }

  async refresh(page) {
    const updated = await Promise.all(this.lists.map((l) => l.load(page)));
    if (!this.bar.childElementCount) {
      const search = el("input", null, { type: "search", placeholder: "Filter tags", "aria-label": "Filter tags", maxlength: "128" });
      search.value = this.q;
      search.addEventListener("input", () => {
        clearTimeout(this.#timer);
        this.#timer = setTimeout(() => {
          this.q = search.value.trim();
          this.refresh(1);
        }, 250);
      });
      const button = el("button", "Refresh", { type: "button", class: "secondary" });
      button.addEventListener("click", () => this.refresh());
      this.updated = el("span", null, { class: "k-muted k-small" });
      this.bar.replaceChildren(search, button, this.updated);
    }
    const oldest = updated.filter(Boolean).sort()[0];
    this.updated.replaceChildren(...(oldest ? ["Updated ", when(oldest)] : []));
  }
}

if (!customElements.get("registry-tags")) customElements.define("registry-tags", Tags);
