// The Secrets tabs (catalog-entity-ui.v1): on a SecretStore, what is in it;
// on an entity, the secrets it names, and those of its instances by
// environment. A folder opens one level at a time, and is in the page's
// fragment (#path=apps/api), so links and Back work. The plugin checks every
// read and never answers a value. Plain markup in their own light DOM, drawn
// with the kit (kit mode).

import { Cursors, pager } from "/_kigumi/ui/pager.js";
import { el, failed, getJSON, icon, menu, properties, refName, secretState, storeState, thead, when } from "./view.js";

const PAGE = 25;

const link = (o) => `#${new URLSearchParams(Object.entries(o).filter(([, v]) => v))}`;

function copyButton(text) {
  return el("button", { type: "button", class: "secondary k-small", "data-k-copy-text": text, "aria-label": `Copy ${text}`, title: "Copy path" }, icon("copy"));
}

// Folder is one folder of a store, a page of it at a time.
class Folder {
  q = "";
  #timer = 0;
  #run = 0;

  // of is the entity whose folder it is, to stay in it; back links to what
  // the folder was opened from.
  constructor(kigumi, box, { store, path = "", of = "", back = null }) {
    Object.assign(this, { kigumi, box, store, path, of, back });
    this.list = el("div");
    this.head = el("div");
    this.search = el("input", { type: "search", placeholder: "Search this folder", "aria-label": "Search this folder", maxlength: "128" });
    this.search.addEventListener("input", () => {
      clearTimeout(this.#timer);
      this.#timer = setTimeout(() => {
        this.q = this.search.value.trim();
        this.show(1);
      }, 250);
    });
    const refresh = el("button", { type: "button", class: "secondary" }, "Refresh");
    refresh.addEventListener("click", () => this.show());
    this.open = el("span");
    box.replaceChildren(this.head, el("div", { class: "k-toolbar" }, this.search, refresh, this.open), this.list);
    this.list.replaceChildren(el("p", { class: "k-muted", role: "status" }, "Loading…"));
  }

  #to(path) {
    return link(this.of ? { of: this.of, store: this.store, path } : { path });
  }

  // crumbs is the whole path. What is above the folder it can't leave is
  // plain text.
  #crumbs(ans) {
    const above = [...(ans.store.location ?? []), ...(ans.root ? ans.root.split("/") : [])];
    const below = ans.path ? ans.path.split("/").slice(ans.root ? ans.root.split("/").length : 0) : [];
    const p = el("span");
    const sep = () => el("span", { class: "k-muted" }, " / ");
    above.forEach((name, i) => {
      if (i) p.append(sep());
      const last = i === above.length - 1;
      p.append(last && below.length ? el("a", { href: this.#to(ans.root) }, name) : el("span", { class: last ? null : "k-muted" }, name));
    });
    below.forEach((name, i) => {
      const at = [...(ans.root ? [ans.root] : []), ...below.slice(0, i + 1)].join("/");
      p.append(sep(), i === below.length - 1 ? el("span", { "aria-current": "location" }, name) : el("a", { href: this.#to(at) }, name));
    });
    return el("div", { class: "k-toolbar" }, p, copyButton([...above, ...below].join("/")));
  }

  // secret is a secret's name, which opens to the properties in it.
  #secret(name, s) {
    const box = el("div", { class: "k-muted k-small" }, "Loading…");
    const d = el("details", null, el("summary", null, icon("lock"), " ", name), box);
    d.addEventListener("toggle", async () => {
      if (!d.open || d.asked) return;
      d.asked = true;
      try {
        const full = await getJSON((p, o) => this.kigumi.fetch(p, o), `/secret?${new URLSearchParams({ store: this.store, key: s.key })}`);
        if (full.state === "unavailable") d.asked = false; // opening it again asks again
        box.replaceChildren(properties(full) ?? (full.message || "No properties to show."));
        if (full.stale) box.append(el("div", null, "The store is unavailable. Last checked ", when(full.checkedAt)));
      } catch (err) {
        d.asked = false; // opening it again asks again
        box.replaceChildren(failed("its properties", err));
      }
    });
    return el("td", null, d);
  }

  #usedBy(s) {
    const td = el("td");
    const users = s.usedBy ?? [];
    users.slice(0, 3).forEach((ref, i) => {
      td.append(i ? ", " : "", el("kigumi-entity-ref", { ref }, el("a", { href: this.kigumi.entityPath(ref) }, refName(ref))));
    });
    const more = users.length - 3;
    if (more > 0) td.append(el("span", { class: "k-muted", title: users.slice(3).join(", ") }, ` and ${more}${s.usedByMore ? "+" : ""} more`));
    else if (s.usedByMore) td.append(el("span", { class: "k-muted" }, users.length ? " and others" : "Entities you can't see"));
    else if (!users.length) td.append(el("span", { class: "k-muted" }, "—"));
    return td;
  }

  #table(ans) {
    const body = el("tbody");
    for (const it of ans.items) {
      const path = ans.path ? `${ans.path}/${it.name}` : it.name;
      if (it.type === "folder") {
        body.append(el("tr", null, el("td", null, icon("folder"), " ", el("a", { href: this.#to(path) }, `${it.name}/`)),
          el("td", { class: "k-muted" }, "Folder"), el("td"), el("td"), el("td", { class: "k-actions" })));
        continue;
      }
      const s = it.secret;
      body.append(el("tr", null, this.#secret(it.name, s), secretState(s), el("td", null, when(s.changedAt)), this.#usedBy(s), menu(s, ans.store)));
    }
    return el("table", null, thead("Name", "State", "Changed", "Used by", ""), body);
  }

  async show(page) {
    const run = ++this.#run;
    const key = `${this.store}|${this.of}|${this.path}|${this.q}`;
    if (this.key !== key) [this.key, this.seen] = [key, new Cursors(`secrets?${key}`)];
    page ??= this.seen.page;
    const ask = { store: this.store, entity: this.of, path: this.path, q: this.q, limit: String(PAGE), cursor: this.seen.cursor(page) };
    let ans;
    try {
      ans = await getJSON((p, o) => this.kigumi.fetch(p, o), `/secrets?${new URLSearchParams(Object.entries(ask).filter(([, v]) => v))}`);
    } catch (err) {
      if (run !== this.#run) return;
      if (err.code === "bad_cursor" && page > 1) return this.show(1);
      const parts = [failed("secrets", err)];
      if (this.path) parts.push(el("p", null, el("a", { href: this.of ? "#" : link({}) }, "Back to the start")));
      this.list.replaceChildren(...parts);
      return;
    }
    if (run !== this.#run) return;
    this.seen.shown(page, ans.items.length, ans.nextCursor);
    this.head.replaceChildren(...(this.back ? [this.back] : []), this.#crumbs(ans));
    this.open.replaceChildren(...(ans.url ? [el("a", { href: ans.url, target: "_blank", rel: "noopener noreferrer" }, `Open in ${ans.store.backend || "the store"} `, icon("external"))] : []));
    const parts = [];
    if (ans.store.state !== "ready") parts.push(el("p", { class: "k-banner k-tone-warning" }, ans.store.message || "The store isn't ready."));
    parts.push(ans.items.length ? this.#table(ans) : el("p", { class: "k-muted" }, this.q ? "No names in this folder match." : "No secrets here yet."));
    if (ans.truncated) parts.push(el("p", { class: "k-muted k-small" }, `This folder has more than can be shown or searched here. Open it in ${ans.store.backend || "the store"} to see the rest.`));
    if (page > 1 || ans.nextCursor) {
      parts.push(pager({
        page, pages: this.seen.pages, more: this.seen.more, start: this.seen.start(), count: ans.items.length, label: "Pages of secrets",
        on: {
          page: async (n) => {
            await this.show(n);
            this.box.scrollIntoView({ block: "start" });
          },
        },
      }));
    }
    this.list.replaceChildren(...parts);
  }
}

// Tab follows the page's fragment.
class Tab extends HTMLElement {
  #on = null;

  connectedCallback() {
    if (this.#on || !this.kigumi) return;
    this.#on = () => this.route(new URLSearchParams(location.hash.slice(1)));
    addEventListener("hashchange", this.#on);
    this.#on();
  }

  disconnectedCallback() {
    removeEventListener("hashchange", this.#on);
    this.#on = null;
  }
}

class Store extends Tab {
  route(at) {
    new Folder(this.kigumi, this, { store: this.kigumi.entityRef, path: at.get("path") ?? "" }).show();
  }
}

class Entity extends Tab {
  #stop = null;
  #folder = false;
  #run = 0;
  #shown = false;

  route(at) {
    if (!this.#stop) {
      this.#stop = this.kigumi.events?.on("secrets.secret.changed.v1", () => this.#folder || this.load(false)) ?? (() => {});
    }
    const [of, store, path] = ["of", "store", "path"].map((k) => at.get(k));
    this.#folder = !!(of && store && path);
    if (this.#folder) {
      const back = el("p", null, el("a", { href: "#" }, "All secrets"));
      // Whose folder it is, when it isn't this entity's own.
      if (of !== this.kigumi.entityRef) back.append(el("span", { class: "k-muted" }, " / "), el("kigumi-entity-ref", { ref: of }, el("a", { href: this.kigumi.entityPath(of) }, refName(of))));
      new Folder(this.kigumi, this, { store, path, of, back }).show();
      return;
    }
    this.#shown = false;
    this.replaceChildren(el("p", { class: "k-muted", role: "status" }, "Loading…"));
    this.load(true);
  }

  disconnectedCallback() {
    super.disconnectedCallback();
    this.#stop?.();
    this.#stop = null;
  }

  // load reads the secrets again. When it isn't the person who asked, a
  // failure leaves what is shown.
  async load(asked) {
    const run = ++this.#run;
    let ans;
    try {
      ans = await getJSON((p, o) => this.kigumi.fetch(p, o), `/entity?${new URLSearchParams({ entity: this.kigumi.entityRef })}`);
    } catch (err) {
      if (run === this.#run && !this.#folder && (asked || !this.#shown)) this.replaceChildren(failed("secrets", err));
      return;
    }
    if (run !== this.#run || this.#folder) return; // asked again, or a folder was opened, meanwhile
    this.#shown = true;
    if (!ans.groups.length) {
      this.replaceChildren(el("p", { class: "k-muted" }, "No secrets yet."));
      return;
    }
    const stores = new Map(ans.stores.map((st) => [st.store, st]));
    const refresh = el("button", { type: "button", class: "secondary" }, "Refresh");
    refresh.addEventListener("click", () => this.load(true));
    this.replaceChildren(el("div", { class: "k-toolbar" }, refresh), ...ans.groups.map((g) => this.#group(g, stores, ans.groups.length > 1)));
    if (ans.more) this.append(el("p", { class: "k-muted k-small" }, "More instances have secrets. Open an instance to see its own."));
  }

  // several is that there are other groups beside this one.
  #group(g, stores, several) {
    const own = g.ref === this.kigumi.entityRef;
    const section = el("section");
    if (own && several) section.append(el("h2", { class: "k-subhead" }, "All environments"));
    if (!own) {
      section.append(el("h2", { class: "k-subhead" }, g.environment ? `${g.environment.title} · ` : null,
        el("kigumi-entity-ref", { ref: g.ref, class: "k-small" }, el("a", { href: this.kigumi.entityPath(g.ref) }, g.title))));
    }
    const body = el("tbody");
    const storeCell = (ref, title) => el("td", null, el("kigumi-entity-ref", { ref }, el("a", { href: this.kigumi.entityPath(ref) }, title || refName(ref))));
    for (const p of g.paths) {
      const at = [...(p.store.location ?? []), p.path].join(" / ");
      const usable = p.store.state !== "notReady";
      const state = el("td", null, storeState(p.store));
      if (p.store.message) state.append(el("div", { class: "k-muted k-small" }, p.store.message));
      body.append(el("tr", null,
        el("td", null, icon("folder"), " ", usable ? el("a", { href: link({ of: g.ref, store: p.store.store, path: p.path }), title: at }, `${p.path}/`) : `${p.path}/`,
          el("div", { class: "k-muted k-small" }, "Folder")),
        storeCell(p.store.store, p.store.title), state, el("td"), el("td", { class: "k-actions" })));
    }
    for (const it of g.items) {
      const st = stores.get(it.store);
      const name = el("td", null, icon("lock"), " ", it.secret.key,
        el("div", { class: "k-muted k-small" }, it.secret.property ? el("span", null, "Property: ", el("code", null, it.secret.property)) : properties(it.secret)),
        el("div", { class: "k-muted k-small" }, "Named in ", el("code", null, it.field)));
      body.append(el("tr", null, name, storeCell(it.store, st?.title), secretState(it.secret), el("td", null, when(it.secret.changedAt)), menu(it.secret, st)));
    }
    if (body.childElementCount) section.append(el("table", null, thead("Secret", "Store", "State", "Changed", ""), body));
    if (g.withheld) section.append(el("p", { class: "k-muted k-small" }, "Some secrets are in stores you can't see into. Ask the store's owner for access."));
    return section;
  }
}

if (!customElements.get("secrets-store")) customElements.define("secrets-store", Store);
if (!customElements.get("secrets-entity")) customElements.define("secrets-entity", Entity);
