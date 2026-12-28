// The Deployments tab (catalog-entity-ui.v1). On a component or resource
// with instances, a grid of where it runs: one row per instance by tier,
// with the version each deploy tool says is live there and its latest
// deployment, then what a tool deploys of it as a whole, such as an app of
// apps. Elsewhere, such as on an instance, each tool's own section:
// what is live, its health and its deployments, newest first, page by
// page. It is plain markup in its own light DOM, drawn with the kit, so
// the page can draw it (kit mode).

import { Cursors, pager } from "/_kigumi/ui/pager.js";
import { format } from "/_kigumi/ui/time.js";

const TAG = "deployments-tab";

// The Runs tab of the workflows plugin, where a deployment's run is shown.
const RUNS_TAB = "workflows/runs";

const TONES = {
  in_progress: "k-tone-info",
  succeeded: "k-tone-ok",
  failed: "k-tone-danger",
  cancelled: "k-tone-warning",
};

const HEALTH_TONES = {
  healthy: "k-tone-ok",
  progressing: "k-tone-info",
  degraded: "k-tone-danger",
};

const WORDS = { in_progress: "in progress" };

// deployment-source.v1's own event: a deploy tool says what it knows of
// an entity changed. The tab asks again SOON after one about what it
// shows, and every LIVE_POLL while events arrive, POLL while not, in case
// one was lost or was not to this user.
const CHANGED = "deployment-source.deployment.changed.v1";
const SOON = 1000;
const LIVE_POLL = 5 * 60 * 1000;
const POLL = 60 * 1000;

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

function date(s) {
  const d = s ? new Date(s) : null;
  return d && !Number.isNaN(d.getTime()) ? d : null;
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

function ago(d) {
  const secs = Math.round((d.getTime() - Date.now()) / 1000);
  for (const [unit, size] of [["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (Math.abs(secs) >= size) return relative.format(Math.round(secs / size), unit);
  }
  return relative.format(secs, "second");
}

// web is whether u is an http(s) address, the only links taken from a tool.
function web(u) {
  try {
    return ["http:", "https:"].includes(new URL(u).protocol);
  } catch {
    return false;
  }
}

function when(s) {
  const d = date(s);
  return d ? el("time", ago(d), { datetime: d.toISOString(), title: format(d) }) : "";
}

function status(d) {
  return el("span", WORDS[d.status] ?? d.status, { class: `k-badge ${TONES[d.status] ?? ""}`.trim() });
}

function health(h) {
  if (!h) return "";
  const b = el("span", h.status, { class: `k-badge ${HEALTH_TONES[h.status] ?? ""}`.trim() });
  if (h.message) b.title = h.message;
  return b;
}

// outOfSync marks a version that is not what is declared, such as in git; one
// that is needs no mark.
function outOfSync(sync) {
  if (sync?.status !== "out_of_sync") return "";
  return el("span", "out of sync", { class: "k-badge k-tone-warning", title: sync.message || "What is live differs from what is declared" });
}

// SYNC is what a tool that compares what is live with what is declared
// found.
const SYNC = { synced: "In sync", unknown: "Unknown" };

// by is who deployed: a person's ref shows their name.
function by(s) {
  if (!s) return "";
  const m = /^user:[^/]+\/(.+)$/.exec(s);
  return m ? m[1] : s;
}

// drift says which tools disagree on what is live, as "A reports 1.4.2,
// B reports 1.5.0", or "" when they agree or fewer than two report one.
function drift(sources) {
  const live = sources.filter((s) => s.current);
  if (new Set(live.map((s) => s.current.version)).size < 2) return "";
  return live.map((s) => `${s.title} reports ${s.current.version}`).join(", ");
}

function driftBanner(text) {
  return el("div", `Deploy tools don't agree on the live version: ${text}.`, { class: "k-banner k-tone-warning", role: "status" });
}

class DeploymentsTab extends HTMLElement {
  #started = false;
  #shown = new Set(); // the entities whose deployments are shown
  #pages = new Map(); // each tool's pages seen of its deployments, by plugin
  #off = null;
  #soon = 0;
  #timer = 0;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.#render()
      .catch((err) => {
        console.error(`${TAG}:`, err);
        this.replaceChildren(el("p", `Couldn't load deployments: ${err.message}. Try again.`, { class: "k-error" }));
      })
      .finally(() => {
        this.#listen();
        this.#schedule();
      });
  }

  disconnectedCallback() {
    this.#off?.();
    this.#off = null;
    clearTimeout(this.#soon);
    clearTimeout(this.#timer);
    this.#started = false;
  }

  // listen asks again soon after a tool says what it knows of a shown
  // entity changed, or that such news may have been missed.
  #listen() {
    const events = this.kigumi.events;
    if (this.#off || !events?.on) return;
    this.#off = events.on("*", (e) => {
      if (!e.relist && !(e.type === CHANGED && this.#shown.has(String(e.subject).toLowerCase()))) return;
      clearTimeout(this.#soon);
      this.#soon = setTimeout(() => this.#refresh(), SOON);
    });
  }

  // schedule asks again after a while, in case an event was lost.
  #schedule() {
    clearTimeout(this.#timer);
    this.#timer = setTimeout(() => this.#refresh(), this.kigumi.events?.live ? LIVE_POLL : POLL);
  }

  // refresh draws what the tools say now, in place, each tool's page as
  // shown; it keeps what is shown when they cannot be asked.
  async #refresh() {
    if (this.isConnected) {
      await this.#render().catch((err) => console.warn(`${TAG}: cannot refresh:`, err));
    }
    if (this.isConnected) this.#schedule();
  }

  // cursors are the pages seen of a tool's deployments, kept across a
  // reload or Back.
  #cursors(plugin) {
    let c = this.#pages.get(plugin);
    if (!c) {
      c = new Cursors(`deployments:${this.kigumi.entityRef}:${plugin}`);
      this.#pages.set(plugin, c);
    }
    return c;
  }

  // paged puts in each tool's answer the page of its deployments shown,
  // when not the first; a tool that no longer takes the page's cursor is
  // shown from its first, with why.
  async #paged(sources) {
    const ref = this.kigumi.entityRef;
    await Promise.all(sources.map(async (s) => {
      if (s.error || s.forbidden) return;
      const c = this.#cursors(s.plugin);
      if (c.page > 1) {
        try {
          const q = new URLSearchParams({ ref, source: s.plugin, cursor: c.cursor() });
          const next = (await this.#get(`/deployments?${q}`)).sources?.[0];
          if (next?.error) throw new Error(next.error);
          if (next?.forbidden) throw new Error("you don't have permission to see them");
          s.items = next?.items ?? [];
          s.nextCursor = next?.nextCursor;
        } catch (err) {
          s.pageError = `Page ${c.page} is no longer available (${err.message}), so the latest are shown.`;
          c.reset();
        }
      }
      c.shown(c.page, s.items?.length ?? 0, s.nextCursor);
    }));
  }

  // go shows page p of a tool's deployments, the others as they are.
  async #go(plugin, p) {
    const c = this.#cursors(plugin);
    c.page = p;
    try {
      await this.#render();
      this.querySelector(`[data-source="${CSS.escape(plugin)}"]`)?.scrollIntoView({ block: "start" });
    } catch (err) {
      this.kigumi.notify?.(`Couldn't load that page: ${err.message}`, { tone: "danger" });
    }
  }

  async #get(path) {
    const r = await this.kigumi.fetch(path, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
    return body;
  }

  async #render() {
    const ref = encodeURIComponent(this.kigumi.entityRef);
    const grid = await this.#get(`/environments?ref=${ref}`);
    this.#shown = new Set([this.kigumi.entityRef, ...grid.rows.map((r) => r.ref)].map((r) => r.toLowerCase()));
    // What the tools say of the entity itself: on one with instances, what
    // deploys them as a whole, such as an app of apps.
    const { sources } = await this.#get(`/deployments?ref=${ref}`);
    await this.#paged(sources);
    if (grid.rows.length) {
      const parts = [this.#grid(grid.rows)];
      if (sources.length) parts.push(el("h2", "As a whole", { class: "k-subhead" }), ...this.#sources(sources));
      this.replaceChildren(...parts);
      return;
    }
    if (!sources.length) {
      this.replaceChildren(el("p", "No deployments yet.", { class: "k-muted" }));
      return;
    }
    this.replaceChildren(...this.#sources(sources));
  }

  // sources draws each tool's answer: one alone without a card, its tool
  // named under it; several as a card each, after a warning when they
  // disagree on what is live.
  #sources(sources) {
    if (sources.length === 1) return [this.#source(sources[0], false)];
    const d = drift(sources);
    return [...(d ? [driftBanner(d)] : []), ...sources.map((s) => this.#source(s, true))];
  }

  // runLink links d to its run on the entity's Runs tab, else to the tool;
  // content is text or a node, such as the version as code.
  #runLink(content, d, ref) {
    const k = this.kigumi;
    if (d.run?.engine && d.run?.id) {
      const href = `${k.entityPath(ref, RUNS_TAB)}#run=${encodeURIComponent(d.run.engine)}/${encodeURIComponent(d.run.id)}`;
      const a = el("a", null, { href });
      a.append(content);
      a.addEventListener("click", (e) => {
        if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
        e.preventDefault();
        k.navigate(href);
      });
      return a;
    }
    const e = web(d.url) ? el("a", null, { href: d.url, target: "_blank", rel: "noopener" }) : el("span");
    e.append(content);
    return e;
  }

  #grid(rows) {
    const k = this.kigumi;
    const table = el("table", null, { class: "k-middle" });
    const head = el("tr");
    for (const h of ["Environment", "Instance", "Live", "Health", "Latest", "Source"]) head.append(el("th", h, { scope: "col" }));
    table.append(el("thead"), el("tbody"));
    table.tHead.append(head);
    for (const r of rows) {
      const env = r.environment ? `${r.environment.title}${r.environment.tier ? ` (${r.environment.tier})` : ""}` : "—";
      const path = k.entityPath(r.ref, `${k.plugin}/deployments`);
      const name = el("a", r.title, { href: path });
      name.addEventListener("click", (e) => {
        if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
        e.preventDefault();
        k.navigate(path);
      });
      const sources = r.sources.length ? r.sources : [null];
      const d = drift(r.sources);
      sources.forEach((s, i) => {
        const tr = el("tr");
        if (i === 0) {
          tr.append(el("td", env, { rowspan: String(sources.length) }));
          const td = el("td", null, { rowspan: String(sources.length) });
          td.append(name);
          // Tools that disagree on what is live there.
          if (d) td.append(" ", el("span", "versions differ", { class: "k-badge k-tone-warning", title: d }));
          tr.append(td);
        }
        if (!s) {
          tr.append(el("td", "Not deployed", { class: "k-muted", colspan: "4" }));
        } else if (s.error) {
          tr.append(el("td", s.error, { class: "k-muted", colspan: "4" }));
        } else {
          const live = el("td");
          live.append(s.current ? this.#runLink(el("code", s.current.version), s.current, r.ref) : el("span", "nothing", { class: "k-muted" }), " ", outOfSync(s.sync));
          const hl = el("td");
          hl.append(health(s.health));
          const latest = el("td");
          const d = s.items[0];
          if (d) {
            // What and how it went on one line, when under it.
            latest.append(this.#runLink(d.version, d, r.ref), " ", status(d));
            const at = when(d.startedAt);
            if (at) {
              const line = el("div", null, { class: "k-small k-muted" });
              line.append(at);
              latest.append(line);
            }
          }
          const src = el("td");
          src.append(web(s.url) ? el("a", s.title, { href: s.url, target: "_blank", rel: "noopener" }) : s.title);
          tr.append(live, hl, latest, src);
        }
        table.tBodies[0].append(tr);
      });
    }
    return table;
  }

  // source draws one tool's answer: as a card titled with the tool when
  // framed, else plainly, with "From <tool>" under what is live.
  #source(s, framed) {
    const section = el("section", null, { "data-source": s.plugin, ...(framed ? { class: "k-card" } : {}) });
    const tool = web(s.url) ? el("a", s.title, { href: s.url, target: "_blank", rel: "noopener" }) : el("span", s.title);
    // Only an answer names the tool; a message says it by itself.
    if (framed && !s.error && !s.forbidden) {
      const title = el("h3", null, { class: "k-subhead" });
      title.append(tool);
      section.append(title);
    }
    if (s.error) {
      section.append(el("p", s.error, { class: "k-error" }));
      return section;
    }
    if (s.forbidden) {
      section.append(el("p", "You don't have permission to see some of its deployments.", { class: "k-muted" }));
      return section;
    }
    // A partial answer: what the tool could not read.
    for (const w of s.warnings ?? []) section.append(el("div", `Some deployments may be missing: ${w}`, { class: "k-banner k-tone-warning", role: "status" }));
    const now = el("dl");
    const row = (term, ...value) => {
      const dd = el("dd");
      dd.append(...value);
      now.append(el("dt", term), dd);
    };
    if (s.current) {
      // The version links to its run, as in the history; when is when it
      // went live, so it says so.
      const at = when(s.current.finishedAt || s.current.startedAt);
      const said = at ? el("span", "deployed ", { class: "k-muted" }) : "";
      if (said) said.append(at);
      row("Live", this.#runLink(el("code", s.current.version), s.current, this.kigumi.entityRef), " ", said);
      if (s.current.revision) row("Revision", el("code", s.current.revision));
    } else {
      row("Live", el("span", "Unknown", { class: "k-muted" }));
    }
    if (s.health) row("Health", health(s.health), s.health.message ? ` ${s.health.message}` : "");
    if (s.sync) row("Sync", outOfSync(s.sync) || SYNC[s.sync.status] || s.sync.status, s.sync.message ? ` ${s.sync.message}` : "");
    if (!framed) row("From", tool);
    section.append(now);

    const table = el("table");
    const head = el("tr");
    for (const h of ["Version", "Status", "Started", "By"]) head.append(el("th", h, { scope: "col" }));
    table.append(el("thead"), el("tbody"));
    table.tHead.append(head);
    const add = (items) => {
      for (const d of items) {
        const tr = el("tr");
        const v = el("td");
        v.append(this.#runLink(d.version, d, this.kigumi.entityRef));
        // The one that is live, which a newer failed or running one may
        // be above.
        if (s.current?.id && d.id === s.current.id) v.append(" ", el("span", "live", { class: "k-badge", title: "Live now" }));
        if (d.message) v.append(el("div", d.message, { class: "k-small k-muted" }));
        const st = el("td");
        st.append(status(d));
        const at = el("td");
        at.append(when(d.startedAt));
        tr.append(v, st, at, el("td", by(d.by)));
        table.tBodies[0].append(tr);
      }
    };
    add(s.items);
    if (s.pageError) section.append(el("div", s.pageError, { class: "k-banner k-tone-warning", role: "status" }));
    section.append(s.items.length ? table : el("p", "No deployments.", { class: "k-muted" }));
    // A tool answers a cursor to its next page, not a count, so the pages
    // run on with "…".
    const c = this.#cursors(s.plugin);
    if (c.pages > 1 || c.page > 1) {
      section.append(pager({
        page: c.page, pages: c.pages, more: c.more, hasNext: c.page < c.pages,
        start: c.start(), count: s.items.length, label: `Pages of ${s.title}'s deployments`,
        on: { page: (p) => this.#go(s.plugin, p) },
      }));
    }
    return section;
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, DeploymentsTab);
