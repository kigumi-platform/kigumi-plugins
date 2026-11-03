const CONFIG = {};
const ICONS = "/_kigumi/ui/icons.svg";

// <kigumi-shell>: the shared page chrome for kigumi plugin pages. The page's
// own markup stays in the light DOM (styled by kit.css) and is shown through a
// slot; the chrome lives in a shadow root and themes itself with the kit tokens.
// All data from core (names, labels, paths) is set with textContent or
// attributes, never parsed as HTML.

const TITLE = CONFIG.title ?? "kigumi";
const THEME_KEY = "kigumi.theme";
const THEMES = ["system", "light", "dark"];
const LEVELS = ["info", "ok", "error"];
const ICON_NAMES = new Set(["home", "list", "shield", "users", "user", "settings", "box", "book", "code",
  "database", "git-branch", "rocket", "chart", "key", "lock", "search", "server", "cloud", "file", "layers"]);
const UNAVAILABLE = "Navigation unavailable. The page still works; try reloading in a moment.";
const SVG_NS = "http://www.w3.org/2000/svg";

// Glyphs for the chrome itself (Lucide shapes, ISC), kept inline so the
// controls draw even if the sprite fails to load.
const GLYPHS = {
  menu: "M4 6h16M4 12h16M4 18h16",
  close: "M18 6 6 18M6 6l12 12",
  chevron: "m6 9 6 6 6-6",
  system: "M4 4h16a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1zM8 21h8M12 16v5",
  light: "M12 8a4 4 0 1 0 0 8 4 4 0 1 0 0-8zM12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41",
  dark: "M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9z",
};

// ---- theme: applied at module load so the page does not flash ----

function readTheme() {
  try {
    const v = localStorage.getItem(THEME_KEY);
    return v === "light" || v === "dark" ? v : "system";
  } catch {
    return "system";
  }
}

function applyTheme(theme) {
  if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme;
  else delete document.documentElement.dataset.theme;
}

function saveTheme(theme) {
  try {
    if (theme === "system") localStorage.removeItem(THEME_KEY);
    else localStorage.setItem(THEME_KEY, theme);
  } catch {
    // Storage blocked (private mode, policy): the choice lasts for this page only.
  }
}

// Kept in memory too, so the choice holds for this page when storage is blocked.
let currentTheme = readTheme();
applyTheme(currentTheme);

// The shell owns the full viewport, so kit.css's centred, padded body is
// relaxed while a shell is on the page. Before shell.js loads the page keeps
// kit.css's padding, so content never sits against the window edge.
try {
  const page = new CSSStyleSheet();
  page.replaceSync("body:has(> kigumi-shell) { max-width: none; margin: 0; padding: 0; }");
  document.adoptedStyleSheets = [...document.adoptedStyleSheets, page];
} catch {
  // Older browsers: the chrome renders inside the padded body instead.
}

// ---- helpers ----

// h builds an element. Strings among children become text nodes; attributes
// starting with "on" become listeners; null/false attributes are skipped.
function h(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? "" : String(v));
  }
  el.append(...children.filter((c) => c != null && c !== false));
  return el;
}

function svg(build) {
  const el = document.createElementNS(SVG_NS, "svg");
  el.setAttribute("class", "icon");
  el.setAttribute("aria-hidden", "true");
  el.setAttribute("viewBox", "0 0 24 24");
  build(el);
  return el;
}

const glyph = (name) => svg((el) => {
  const p = document.createElementNS(SVG_NS, "path");
  p.setAttribute("d", GLYPHS[name]);
  el.append(p);
});

const spriteIcon = (name) => svg((el) => {
  const use = document.createElementNS(SVG_NS, "use");
  use.setAttribute("href", `${ICONS}#i-${name}`);
  el.append(use);
});

// A nav icon: the sprite symbol when known, else the label's first letter.
function navIcon(item) {
  if (ICON_NAMES.has(item.icon)) return spriteIcon(item.icon);
  return h("span", { class: "letter", "aria-hidden": "true" }, String(item.label ?? "?").charAt(0).toUpperCase() || "?");
}

// Only same-site absolute paths become links or form targets: no scheme
// ("javascript:"), and no "/" followed by "/", "\\" or an ASCII control or space,
// which browsers normalise to a network-path reference ("//host").
const isPath = (p) => typeof p === "string" && /^\/(?![\/\\\x00-\x20])/.test(p);

const signInURL = (login) =>
  login + (login.includes("?") ? "&" : "?") + "next=" + encodeURIComponent(location.pathname + location.search);

async function fetchJSON(url) {
  const res = await fetch(url, { credentials: "same-origin", headers: { Accept: "application/json" } });
  if (!res.ok) throw Object.assign(new Error(`${url}: HTTP ${res.status}`), { status: res.status });
  return res.json();
}

// The nav item whose path (trailing "/" trimmed) is the longest prefix of
// pathname at a segment boundary.
function currentItem(items, pathname) {
  let best = null;
  let bestLen = -1;
  for (const item of items) {
    const p = item.path.replace(/\/+$/, "");
    const hit = pathname === p || pathname.startsWith(p + "/");
    if (hit && p.length > bestLen) [best, bestLen] = [item, p.length];
  }
  return best;
}

function deferred() {
  let resolve;
  const promise = new Promise((r) => { resolve = r; });
  return { promise, resolve };
}

// ---- styles ----

const STYLE = `
:host { display: block; min-width: 0; overflow-x: clip; min-height: 100vh; min-height: 100dvh; color: var(--k-fg); background: var(--k-bg);
  font: 15px/1.6 var(--k-font); -webkit-font-smoothing: antialiased; --bar: 3.5rem; --side: 15rem; }
*, *::before, *::after { box-sizing: border-box; }
[hidden] { display: none !important; }
a { color: inherit; text-decoration: none; }
button { font: inherit; color: inherit; background: none; border: 1px solid transparent; border-radius: var(--k-radius); cursor: pointer; }
:focus-visible { outline: 2px solid var(--k-accent); outline-offset: 2px; }
.icon { width: 1.1rem; height: 1.1rem; flex: none; fill: none; stroke: currentColor; stroke-width: 1.8;
  stroke-linecap: round; stroke-linejoin: round; }
.skip { position: absolute; left: 0.75rem; top: -3rem; z-index: 50; padding: 0.4rem 0.8rem; border-radius: var(--k-radius);
  background: var(--k-accent); color: var(--k-accent-fg); }
.skip:focus { top: 0.6rem; }

header { min-width: 0; position: sticky; top: 0; z-index: 30; display: flex; align-items: center; gap: 0.35rem; height: var(--bar);
  padding: 0 0.9rem; border-bottom: 1px solid var(--k-line);
  background: color-mix(in oklab, var(--k-bg) 82%, transparent); backdrop-filter: saturate(1.5) blur(12px); }
.brand { display: flex; align-items: center; gap: 0.6rem; padding: 0.25rem 0.4rem; margin-right: auto;
  border-radius: var(--k-radius); font-weight: 600; letter-spacing: -0.015em; min-width: 0; }
.brand span:last-child { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.mark { display: grid; place-items: center; width: 1.6rem; height: 1.6rem; flex: none; border-radius: 7px;
  font-size: 0.8rem; color: var(--k-accent-fg); background: var(--k-accent);
  box-shadow: inset 0 0 0 1px rgb(255 255 255 / 0.12), 0 1px 2px rgb(0 0 0 / 0.15); }
.ibtn { display: inline-grid; place-items: center; width: 2.15rem; height: 2.15rem; color: var(--k-muted); }
.ibtn:hover, .ubtn:hover, .ubtn[aria-expanded="true"] { color: var(--k-fg); background: var(--k-soft); }
#menu-btn { display: none; margin-left: -0.3rem; }

.user { position: relative; display: flex; align-items: center; gap: 0.5rem; }
.ubtn { display: flex; align-items: center; gap: 0.5rem; height: 2.15rem; padding: 0 0.45rem 0 0.25rem;
  font-size: 0.875rem; font-weight: 500; max-width: 14rem; }
.ubtn .name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ubtn .icon { width: 0.9rem; color: var(--k-muted); }
.avatar { display: grid; place-items: center; width: 1.6rem; height: 1.6rem; flex: none; border-radius: 50%;
  font-size: 0.72rem; font-weight: 600; color: var(--k-accent);
  background: color-mix(in oklab, var(--k-accent) 14%, var(--k-surface, var(--k-bg))); }
.pop { position: absolute; right: 0; top: calc(100% + 0.4rem); width: 17rem; padding: 0.4rem; z-index: 40;
  background: var(--k-surface, var(--k-bg)); border: 1px solid var(--k-line); border-radius: calc(var(--k-radius) + 2px);
  box-shadow: 0 12px 32px -8px rgb(0 0 0 / 0.22), 0 2px 6px rgb(0 0 0 / 0.06); }
.who { display: grid; gap: 0.1rem; padding: 0.55rem 0.65rem 0.65rem; overflow-wrap: anywhere; }
.who strong { font-weight: 600; font-size: 0.9rem; }
.who .muted { color: var(--k-muted); font-size: 0.8rem; }
.chips { display: flex; flex-wrap: wrap; gap: 0.3rem; margin-top: 0.45rem; }
.chip { padding: 0 0.5rem; font-size: 0.72rem; line-height: 1.6; color: var(--k-muted); background: var(--k-soft);
  border: 1px solid var(--k-line); border-radius: 999px; }
.pop form { margin: 0; padding-top: 0.35rem; border-top: 1px solid var(--k-line); }
.pop form button { width: 100%; text-align: left; padding: 0.42rem 0.65rem; font-size: 0.875rem; }
.pop form button:hover { background: var(--k-soft); }
.signin { padding: 0.3rem 0.8rem; font-size: 0.875rem; font-weight: 500; border-radius: var(--k-radius);
  color: var(--k-accent-fg); background: var(--k-accent); }
.signin:hover { filter: brightness(1.1); }
.guest { font-size: 0.8rem; color: var(--k-muted); }

.frame { display: grid; min-width: 0; grid-template-columns: var(--side) minmax(0, 1fr); }
nav { position: sticky; top: var(--bar); align-self: start; height: calc(100dvh - var(--bar)); overflow-y: auto;
  display: grid; align-content: start; gap: 1px; padding: 0.85rem 0.6rem; border-right: 1px solid var(--k-line); }
nav a { display: flex; align-items: center; gap: 0.65rem; padding: 0.4rem 0.6rem; border-radius: 6px;
  color: var(--k-muted); font-size: 0.875rem; font-weight: 500; }
nav a:hover { color: var(--k-fg); background: var(--k-soft); }
nav a[aria-current="page"] { color: var(--k-fg); background: var(--k-soft); }
nav a[aria-current="page"] .icon, nav a[aria-current="page"] .letter { color: var(--k-accent); }
nav a span:last-child { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.letter { display: grid; place-items: center; width: 1.1rem; height: 1.1rem; flex: none; border-radius: 4px;
  font-size: 0.65rem; font-weight: 700; border: 1.5px solid currentColor; }
.scrim { display: none; }
main { width: 100%; max-width: 1200px; margin: 0 auto; padding: 2rem 2.5rem 4rem; outline: none; min-width: 0; }
.banner { display: flex; gap: 0.6rem; align-items: center; margin: 0 0 1.25rem; padding: 0.65rem 0.9rem; font-size: 0.875rem;
  color: var(--k-fg); background: color-mix(in oklab, var(--k-danger) 7%, var(--k-surface, var(--k-bg)));
  border: 1px solid color-mix(in oklab, var(--k-danger) 30%, var(--k-line)); border-radius: var(--k-radius); }
.banner::before { content: ""; width: 0.5rem; height: 0.5rem; flex: none; border-radius: 50%; background: var(--k-danger); }

.toasts { position: fixed; right: 1rem; bottom: 1rem; z-index: 60; display: grid; gap: 0.5rem; justify-items: end; }
.toast { display: flex; align-items: center; gap: 0.6rem; max-width: 24rem; padding: 0.65rem 0.95rem; font-size: 0.875rem;
  background: var(--k-surface, var(--k-bg)); border: 1px solid var(--k-line); border-radius: var(--k-radius);
  box-shadow: 0 10px 28px -10px rgb(0 0 0 / 0.3); animation: rise 0.18s ease-out; }
.toast::before { content: ""; width: 0.5rem; height: 0.5rem; flex: none; border-radius: 50%; background: var(--k-accent); }
.toast.ok::before { background: var(--k-ok); }
.toast.error::before { background: var(--k-danger); }
@keyframes rise { from { opacity: 0; transform: translateY(6px); } }

:host([bare]) main { display: grid; place-items: center; min-height: calc(100dvh - var(--bar)); max-width: none; padding: 2rem 1rem; }
.card { width: min(100%, 26rem); padding: 2rem; background: var(--k-surface, var(--k-bg)); border: 1px solid var(--k-line);
  border-radius: calc(var(--k-radius) + 4px); box-shadow: 0 1px 2px rgb(0 0 0 / 0.04), 0 16px 40px -20px rgb(0 0 0 / 0.18); }

@media (max-width: 767.98px) {
  #menu-btn { display: inline-grid; }
  .frame { display: block; min-width: 0; }
  nav { position: fixed; z-index: 35; left: 0; top: var(--bar); bottom: 0; width: min(18rem, 85vw); height: auto;
    background: var(--k-bg); transform: translateX(-100%); visibility: hidden;
    transition: transform 0.2s ease, visibility 0s linear 0.2s; }
  .open nav { transform: none; visibility: visible; transition: transform 0.2s ease; box-shadow: 0 0 40px rgb(0 0 0 / 0.25); }
  .open .scrim { display: block; position: fixed; inset: var(--bar) 0 0; z-index: 34; background: rgb(0 0 0 / 0.35); }
  main { padding: 1.25rem 1rem 3rem; }
  .ubtn .name, .ubtn > .icon { display: none; }
}
@media (prefers-reduced-motion: reduce) { * { transition: none !important; animation: none !important; } }
`;

// ---- the element ----

class KigumiShell extends HTMLElement {
  static icons = ICON_NAMES;

  #me = deferred();
  #nav = deferred();
  #user;
  #items;
  #root = null; // shadow root parts, set on first render
  #started = false;
  #onKey = (e) => this.#key(e);
  #onClick = (e) => this.#outside(e);

  constructor() {
    super();
    // Created here so pages can await them before the element connects.
    this.#user = this.#me.promise.then((m) => m?.user ?? null, () => null);
    this.#items = this.#nav.promise.then((n) => (Array.isArray(n) ? n.filter((i) => isPath(i?.path)) : []), () => []);
  }

  /** Promise of the signed-in user ({sub, name?, email?, groups, guest}) or null. */
  get user() { return this.#user; }
  /** Promise of the nav items [{label, icon, order, path}], [] when unavailable. */
  get nav() { return this.#items; }

  /** "system", "light" or "dark"; setting it saves and applies the choice. */
  get theme() { return currentTheme; }
  set theme(value) {
    currentTheme = THEMES.includes(value) ? value : "system";
    saveTheme(currentTheme);
    applyTheme(currentTheme);
    this.#syncTheme();
  }

  connectedCallback() {
    document.addEventListener("keydown", this.#onKey);
    document.addEventListener("click", this.#onClick);
    if (this.#started) return; // moved in the DOM: keep the chrome and data
    this.#started = true;
    if (!this.#root) this.#render();
    if (this.hasAttribute("bare")) {
      this.#me.resolve(null);
      this.#nav.resolve([]);
      return;
    }
    const meP = fetchJSON("/_kigumi/me");
    const navP = fetchJSON("/_kigumi/nav");
    this.#me.resolve(meP);
    this.#nav.resolve(navP);
    this.#load(meP, navP);
  }

  disconnectedCallback() {
    document.removeEventListener("keydown", this.#onKey);
    document.removeEventListener("click", this.#onClick);
  }

  /** Shows a toast; level is "info", "ok" or "error". Hidden after 5 s. */
  notify(message, level = "info") {
    if (!this.#root) this.#render();
    const toast = h("div", { class: `toast ${LEVELS.includes(level) ? level : "info"}` }, String(message));
    this.#root.toasts.append(toast);
    setTimeout(() => toast.remove(), 5000);
  }

  #render() {
    const shadow = this.shadowRoot ?? this.attachShadow({ mode: "open" });
    const bare = this.hasAttribute("bare");
    const r = (this.#root = {});
    r.theme = h("button", { class: "ibtn", type: "button", onclick: () => this.#cycleTheme() });
    r.main = h("main", { id: "main", tabindex: "-1" });
    r.toasts = h("div", { class: "toasts", role: "status", "aria-live": "polite" });
    const brand = h("a", { class: "brand", href: "/" },
      h("span", { class: "mark", "aria-hidden": "true" }, TITLE.charAt(0).toUpperCase()), h("span", {}, TITLE));
    const skip = h("a", { class: "skip", href: "#main", onclick: (e) => { e.preventDefault(); r.main.focus(); } }, "Skip to content");
    shadow.replaceChildren(h("style", {}, STYLE));

    if (bare) {
      r.main.append(h("div", { class: "card" }, h("slot")));
      shadow.append(h("header", {}, brand, r.theme), r.main, r.toasts);
    } else {
      r.menu = h("button", { id: "menu-btn", class: "ibtn", type: "button", "aria-controls": "nav", "aria-expanded": "false",
        "aria-label": "Navigation", onclick: () => this.#drawer(!r.frame.classList.contains("open")) }, glyph("menu"));
      r.user = h("div", { class: "user" });
      r.nav = h("nav", { id: "nav", "aria-label": "Main" });
      r.nav.addEventListener("click", (e) => { if (e.target.closest("a")) this.#drawer(false); });
      r.banner = h("div", { class: "banner", role: "alert", hidden: true });
      r.main.append(r.banner, h("slot"));
      r.frame = h("div", { class: "frame" }, r.nav, h("div", { class: "scrim", onclick: () => this.#drawer(false) }), r.main);
      shadow.append(skip, h("header", {}, r.menu, brand, r.theme, r.user), r.frame, r.toasts);
    }
    this.#syncTheme();
  }

  async #load(meP, navP) {
    const [me, nav] = await Promise.allSettled([meP, navP]);
    const info = me.status === "fulfilled" && me.value && typeof me.value === "object" ? me.value : null;
    const login = isPath(info?.login) ? info.login : null;
    if (nav.status === "rejected" && nav.reason?.status === 401 && login) {
      location.assign(signInURL(login)); // anonymous and the platform needs a login
      return;
    }
    if (info) this.#renderUser(info, login);
    this.#renderNav(await this.#items);
    if (!info || nav.status === "rejected") {
      this.#root.banner.textContent = UNAVAILABLE;
      this.#root.banner.hidden = false;
    }
  }

  #renderNav(items) {
    const current = currentItem(items, location.pathname);
    this.#root.nav.replaceChildren(...items.map((item) =>
      h("a", { href: item.path, "aria-current": item === current ? "page" : null },
        navIcon(item), h("span", {}, String(item.label ?? item.path)))));
  }

  #renderUser(me, login) {
    const u = me.user && typeof me.user === "object" ? me.user : null;
    const box = this.#root.user;
    if (!u || u.guest) {
      if (u) box.append(h("span", { class: "guest" }, "Guest"));
      if (login) box.append(h("a", { class: "signin", href: signInURL(login) }, "Sign in"));
      return;
    }
    const name = String(u.name || u.sub || "");
    const groups = Array.isArray(u.groups) ? u.groups : [];
    const pop = h("div", { class: "pop", id: "user-menu", hidden: true },
      h("div", { class: "who" },
        h("strong", {}, name),
        u.email ? h("span", { class: "muted" }, String(u.email)) : null,
        u.name && u.sub ? h("span", { class: "muted" }, String(u.sub)) : null,
        groups.length ? h("div", { class: "chips", "aria-label": "Groups" }, ...groups.map((g) => h("span", { class: "chip" }, String(g)))) : null),
      isPath(me.logout)
        ? h("form", { method: "post", action: me.logout }, h("button", { type: "submit" }, "Sign out"))
        : null);
    const btn = h("button", { class: "ubtn", type: "button", "aria-expanded": "false", "aria-controls": "user-menu", "aria-label": name,
      onclick: () => this.#userMenu(pop.hidden) },
      h("span", { class: "avatar", "aria-hidden": "true" }, name.charAt(0).toUpperCase()), h("span", { class: "name" }, name), glyph("chevron"));
    this.#root.userBtn = btn;
    this.#root.userPop = pop;
    box.append(btn, pop);
  }

  #userMenu(open) {
    const { userBtn, userPop } = this.#root;
    if (!userBtn) return;
    userPop.hidden = !open;
    userBtn.setAttribute("aria-expanded", String(open));
  }

  #drawer(open) {
    const { frame, menu } = this.#root;
    if (!frame) return;
    frame.classList.toggle("open", open);
    menu.setAttribute("aria-expanded", String(open));
    menu.replaceChildren(glyph(open ? "close" : "menu"));
    if (open) this.#root.nav.querySelector("a")?.focus();
  }

  #key(e) {
    if (e.key !== "Escape" || !this.#root) return;
    const { userPop, userBtn, frame, menu } = this.#root;
    if (userPop && !userPop.hidden) {
      this.#userMenu(false);
      userBtn.focus();
    } else if (frame?.classList.contains("open")) {
      this.#drawer(false);
      menu.focus();
    }
  }

  // Closes the user menu on a click anywhere outside it.
  #outside(e) {
    const { user, userPop } = this.#root ?? {};
    if (userPop && !userPop.hidden && !e.composedPath().includes(user)) this.#userMenu(false);
  }

  #cycleTheme() {
    this.theme = THEMES[(THEMES.indexOf(this.theme) + 1) % THEMES.length];
  }

  #syncTheme() {
    const btn = this.#root?.theme;
    if (!btn) return;
    const theme = currentTheme;
    btn.setAttribute("aria-label", `Theme: ${theme}`);
    btn.title = `Theme: ${theme}`;
    btn.replaceChildren(glyph(theme));
  }
}

if (!customElements.get("kigumi-shell")) customElements.define("kigumi-shell", KigumiShell);
