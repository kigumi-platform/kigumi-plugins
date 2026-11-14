// The Tokens card on the Overview tab of catalog ServiceAccount entities
// (catalog-entity-ui.v1): how many of the account's tokens are in force,
// when the next one stops and when one was last used, for members of the
// group that owns it, with a link to manage them. It is plain markup in its
// own light DOM, drawn with the kit, so the page can draw it (kit mode).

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
    const r = await k.fetch(`/tokens?account=${encodeURIComponent(k.entityRef)}`, { headers: { Accept: "application/json" } });
    const body = await r.json().catch(() => ({}));
    if (r.status === 404) {
      this.replaceChildren(el("p", "The members of the group that owns this account make and revoke its tokens.", { class: "k-muted" }));
      return;
    }
    if (!r.ok) throw new Error(body?.error?.message ?? `HTTP ${r.status}`);

    const live = (body.items ?? []).filter((it) => !it.ended);
    const dl = el("dl");
    const row = (term, value) => {
      const dd = el("dd");
      dd.append(value);
      dl.append(el("dt", term), dd);
    };
    row("In force", live.length ? String(live.length) : "None");
    // When the next token stops: it expires, or stops unless used first.
    const stops = live.map((it) => new Date(it.idleUntil && it.idleUntil < it.expires ? it.idleUntil : it.expires)).sort((a, b) => a - b);
    if (stops.length) {
      const next = stops[0];
      const dd = el("span", `${df.format(next)} (${relative(next)})`);
      if (next.getTime() - Date.now() < 7 * DAY) dd.className = "k-badge k-tone-warning";
      row("Next stops", dd);
    }
    const used = live.map((it) => it.lastUsed).filter(Boolean).sort().at(-1);
    if (live.length) row("Last used", used ? relative(new Date(used)) : "Never");

    const more = el("p");
    const link = el("a", "Manage tokens", { href: "#" });
    link.addEventListener("click", (e) => {
      e.preventDefault();
      k.navigate(`${k.basePath}/accounts?account=${encodeURIComponent(k.entityRef)}`);
    });
    more.append(link);
    this.replaceChildren(dl, more);
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, AccountTokens);
