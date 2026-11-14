// The Tokens card on the Overview tab of catalog ServiceAccount and User
// entities (catalog-entity-ui.v1): how many of the account's or person's
// tokens are in force, when the next one expires and when one was last used,
// with a link to manage them. An account's shows to its owning group's
// members and administrators; a person's to them and administrators, who
// also get Revoke all API tokens in the entity's menu, for offboarding. It
// is plain markup in its own light DOM, drawn with the kit, so the page can
// draw it (kit mode).

const TAG = "auth-token-account";
const DAY = 86400000;

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

const df = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });
const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

function relative(d) {
  const days = Math.round((d.getTime() - Date.now()) / DAY);
  if (Math.abs(days) >= 1) return rtf.format(days, "day");
  const hours = Math.round((d.getTime() - Date.now()) / 3600000);
  return hours ? rtf.format(hours, "hour") : "now";
}

class AccountTokens extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.replaceChildren(el("p", "Loading…", { class: "k-muted" }));
    this.#render().catch((err) => {
      console.error(`${TAG}:`, err);
      this.replaceChildren(el("p", `Tokens are unavailable (${err.message}).`, { class: "k-muted" }));
    });
  }

  async #render() {
    const k = this.kigumi;
    const person = k.entityRef.startsWith("user:");
    const query = person ? `?user=${encodeURIComponent(k.entityRef)}&status=active&limit=200` : `?account=${encodeURIComponent(k.entityRef)}`;
    const r = await k.fetch(`/tokens${query}`, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (r.status === 404 || r.status === 403) {
      this.replaceChildren(el("p", person ? "Only they and administrators see their tokens."
        : "The members of the group that owns this account make and revoke its tokens.", { class: "k-muted" }));
      return;
    }
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);
    if (person && body.manage) this.#offerRevokeAll();

    const live = (body.items ?? []).filter((it) => !it.ended);
    const dl = el("dl");
    const row = (term, value) => {
      const dd = el("dd");
      dd.append(value);
      dl.append(el("dt", term), dd);
    };
    row("In force", live.length ? String(live.length) : "None");
    // A person's tokens stop while kigumi does not know them active.
    const active = live[0]?.owner?.active;
    if (active && (!active.lastActive || (active.until && new Date(active.until) < new Date()))) {
      row("Status", el("span", "Paused until they sign in", { class: "k-badge k-tone-danger" }));
    }
    // When the next token stops: it expires, or stops unless used first.
    const stops = live.map((it) => new Date(it.idleUntil && it.idleUntil < it.expires ? it.idleUntil : it.expires)).sort((a, b) => a - b);
    if (stops.length) {
      const next = stops[0];
      const dd = el("span", `${df.format(next)} (${relative(next)})`);
      if (next.getTime() - Date.now() < 7 * DAY) dd.className = "k-badge k-tone-warning";
      dd.title = "When the first token expires, or stops because it went unused";
      row("Next expiry", dd);
    }
    const used = live.map((it) => it.lastUsed).filter(Boolean).sort().at(-1);
    if (live.length) row("Last used", used ? relative(new Date(used)) : "Never");

    const more = el("p");
    const link = el("a", "Manage tokens", { href: "#" });
    link.addEventListener("click", (e) => {
      e.preventDefault();
      // A person's tokens are theirs to see on their own page, or every
      // user's page for administrators.
      k.navigate(!person ? `${k.basePath}/accounts?account=${encodeURIComponent(k.entityRef)}`
        : body.manage ? `${k.basePath}/all?user=${encodeURIComponent(k.entityRef)}` : `${k.basePath}/`);
    });
    more.append(link);
    this.replaceChildren(dl, more);
  }

  #revokeAll = null;

  // offerRevokeAll adds Revoke all API tokens to the entity's menu, for
  // administrators offboarding someone. Revoking is defensive: it needs no
  // recent sign-in.
  #offerRevokeAll() {
    const k = this.kigumi;
    if (this.#revokeAll || !k.actions?.register) return;
    this.#revokeAll = k.actions.register({ id: "revoke-all", title: "Revoke all API tokens", tone: "danger" }, async () => {
      const ok = await k.confirm({
        title: "Revoke all API tokens?",
        message: `Everything using ${k.entity?.metadata?.name ?? "their"}'s tokens loses access at once. This cannot be undone.`,
        confirm: "Revoke all", tone: "danger",
      });
      if (ok !== true && ok?.confirmed !== true) return;
      const r = await k.fetch(`/tokens?user=${encodeURIComponent(k.entityRef)}`, { method: "DELETE", headers: { Accept: "application/json" } });
      const body = await r.json().catch(() => ({}));
      if (!r.ok) {
        k.notify(body?.error?.message ?? `Revoking failed (HTTP ${r.status}).`, { tone: "danger" });
        return;
      }
      k.notify(`Revoked ${body.revoked} token${body.revoked === 1 ? "" : "s"}.`, { tone: "ok" });
      this.#render().catch((err) => console.error(`${TAG}:`, err));
    });
  }

  disconnectedCallback() {
    this.#revokeAll?.();
    this.#revokeAll = null;
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, AccountTokens);
