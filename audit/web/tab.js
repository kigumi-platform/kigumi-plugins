// The Audit tab (catalog-entity-ui.v1): what was done to the entity, and
// for a user, service account or group, what it or its members did; newest
// first, with each event's details in a dialog. It is plain markup in its
// own light DOM, drawn with the kit, so the page can draw it (kit mode).
import { el, table, details } from "./render.js";
import { pager } from "/_kigumi/ui/pager.js";

const TAG = "audit-tab";
const MAX_OFFSET = 10000;

class AuditTab extends HTMLElement {
  #started = false;
  #size = 50;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.#show(1);
  }

  disconnectedCallback() {
    this.#started = false;
  }

  async #get(path) {
    const r = await this.kigumi.fetch(path, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
    return body;
  }

  // open shows an event's details in a dialog, as the Audit page does,
  // with kit classes only: the page's copy of the tab keeps no styles.
  #open = (item) => {
    let dialog = this.querySelector("dialog");
    if (!dialog) {
      dialog = el("dialog", null, { class: "k-dialog k-dialog-wide" });
      // Nothing is lost by closing it, so a click beside it closes it too.
      dialog.addEventListener("click", (e) => {
        if (e.target === dialog) dialog.close();
      });
      this.append(dialog);
    }
    const head = el("header");
    head.append(el("h2", "Event"));
    const body = details(item, this.kigumi, { get: (path) => this.#get(path), open: this.#open, entity: this.kigumi.entityRef });
    body.classList.add("k-dialog-body");
    body.tabIndex = -1;
    body.autofocus = true; // not the first button in it
    const foot = el("footer");
    const close = el("button", "Close", { type: "button", class: "secondary" });
    close.addEventListener("click", () => dialog.close());
    foot.append(close);
    dialog.replaceChildren(head, body, foot);
    dialog.showModal();
  };

  #show(p) {
    this.#load(p).catch((err) => {
      this.replaceChildren(el("p", `Couldn't load the audit trail: ${err.message}`, { class: "k-error" }));
    });
  }

  async #load(p) {
    const q = new URLSearchParams({ entity: this.kigumi.entityRef, limit: String(this.#size) });
    if (p > 1) q.set("offset", String((p - 1) * this.#size));
    const answer = await this.#get(`/events?${q}`);
    const kind = this.kigumi.entityRef.split(":")[0];
    const about = ["user", "serviceaccount"].includes(kind)
      ? "Changes to it and to what it owns, and actions it took."
      : kind === "group" ? "Changes to it and to what it owns, and actions its members took as members." : "Changes to it.";
    const intro = el("p", `${about} Recent weeks are kept here; older events are in core's audit log, and in any other audit sinks set up.`, { class: "k-meta" });
    if (!answer.items.length && p === 1) {
      this.replaceChildren(intro, el("p", "Nothing recorded.", { class: "k-muted" }));
      return;
    }
    const total = answer.total ?? 0;
    const nav = pager({
      page: p, pages: Math.max(1, Math.ceil(total / this.#size)), more: !!answer.totalCapped,
      // The store skips at most MAX_OFFSET; past that, the Audit page's filters narrow it.
      hasNext: p * this.#size < total || (!!answer.totalCapped && p * this.#size <= MAX_OFFSET),
      start: (p - 1) * this.#size, count: answer.items.length, total, capped: !!answer.totalCapped, size: this.#size,
      label: "Pages of events",
      on: {
        page: (n) => this.#show(n),
        size: (n) => { this.#size = n; this.#show(1); },
      },
    });
    this.replaceChildren(intro, table(answer.items, this.#open, this.kigumi), nav);
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, AuditTab);
