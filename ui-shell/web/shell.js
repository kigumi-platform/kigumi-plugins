// The picker element is its own module.
import "./picker.js";
import { highlightAll } from "./highlight.js";
import { fitTabs } from "./tabs.js";
import { Badges, ref as badgeRef } from "./badges.js";
import { elsewhere, fresh, summary, where } from "./popups.js";
import { formatter, remember as rememberZone, timeZone } from "./time.js";

const CONFIG = {};
const ICONS = "/_kigumi/ui/icons.svg";

// <kigumi-shell>: the shared page chrome for kigumi plugin pages. The page's
// own markup stays in the light DOM (styled by kit.css) and is shown through a
// slot; the chrome lives in a shadow root and themes itself with the kit tokens.
// All data from core (names, labels, paths) is set with textContent or
// attributes, never parsed as HTML.

const TITLE = CONFIG.title ?? "kigumi";
// Branding images, as URLs under /_kigumi/ui/: the logo is kigumi's and the
// favicon is the logo unless one is configured. No LOGO_DARK means none.
const LOGO = CONFIG.logo;
const LOGO_DARK = CONFIG.logoDark;
const FAVICON = CONFIG.favicon;
// Plugins' top bar items to show, as "plugin/id", in order; unset means all.
const GUIDE = CONFIG.guide || null; // where User guide goes, checked by the plugin
const HEADER = Array.isArray(CONFIG.header) ? CONFIG.header : null;
const THEME_KEY = "kigumi.theme";
// The user whose theme this browser last saved with core, or took from it.
const THEME_SAVED_KEY = "kigumi.theme-saved";
const NAV_KEY = "kigumi.nav";
const CACHE_KEY = "kigumi.shell.v1";
const THEMES = ["system", "light", "dark"];
const LEVELS = ["info", "ok", "warning", "error"];
const POPUP_FOR = 8000; // how long a pop-up stays when not pointed at
const ICON_NAMES = new Set(["home", "list", "shield", "users", "user", "settings", "box", "book", "code",
  "database", "git-branch", "rocket", "chart", "key", "lock", "search", "server", "cloud", "file", "layers", "bell", "calendar",
  "link", "check", "webhook", "wand", "clipboard-check", "rss", "clock", "upload", "user-check"]);
const UNAVAILABLE = "Couldn't load the navigation. The page still works; try reloading in a moment.";
const SVG_NS = "http://www.w3.org/2000/svg";

// Glyphs for the chrome itself (Lucide shapes, ISC), kept inline so the
// controls draw even if the sprite fails to load.
const GLYPHS = {
  menu: "M4 6h16M4 12h16M4 18h16",
  close: "M18 6 6 18M6 6l12 12",
  chevron: "m6 9 6 6 6-6",
  light: "M12 8a4 4 0 1 0 0 8 4 4 0 1 0 0-8zM12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41",
  dark: "M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9z",
  panel: "M5 3h14a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2zM9 3v18",
  monitor: "M4 3h16a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2zM8 21h8M12 17v4",
  logout: "M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9",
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
  stillColors(() => {
    if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme;
    else delete document.documentElement.dataset.theme;
  });
}

// stillColors runs change with colour transitions off (kit.css, while
// <html data-k-theme-change>), so the whole page changes theme at once
// rather than buttons and fields fading after it. They come back two
// frames later, once the new colours are drawn.
function stillColors(change) {
  const root = document.documentElement;
  root.dataset.kThemeChange = "";
  change();
  requestAnimationFrame(() => requestAnimationFrame(() => delete root.dataset.kThemeChange));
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

// setTheme applies a theme here and keeps it in this browser.
function setTheme(theme) {
  currentTheme = THEMES.includes(theme) ? theme : "system";
  saveTheme(currentTheme);
  applyTheme(currentTheme);
}

// Whether this browser's theme is sub's from core: once it is, core's
// choice wins over the one kept here.
function themeSaved(sub) {
  try {
    return localStorage.getItem(THEME_SAVED_KEY) === sub;
  } catch {
    return false;
  }
}

function markThemeSaved(sub) {
  try {
    localStorage.setItem(THEME_SAVED_KEY, sub);
  } catch {
    // Storage blocked: core's choice applies at each page load instead.
  }
}

// The OS preference, used while the theme is "system".
const darkQuery = (() => {
  try {
    return matchMedia("(prefers-color-scheme: dark)");
  } catch {
    return null;
  }
})();

// "light" or "dark": the theme in effect, from the stored choice or the OS.
const effectiveTheme = () =>
  currentTheme === "system" ? (darkQuery?.matches ? "dark" : "light") : currentTheme;

// The logo URL for a theme: the dark variant when there is one.
const logoFor = (theme) => (theme === "dark" && LOGO_DARK) || LOGO;

// ---- sidebar: on wide screens it can collapse to a rail of icons. Kept in
// localStorage and set on <html> at module load, where kit.css narrows
// --k-shell-side from it, so pages open at the chosen width. ----

function readRail() {
  try {
    return localStorage.getItem(NAV_KEY) === "rail";
  } catch {
    return false;
  }
}

function applyRail(rail) {
  if (rail) document.documentElement.dataset.kNav = "rail";
  else delete document.documentElement.dataset.kNav;
}

function saveRail(rail) {
  try {
    if (rail) localStorage.setItem(NAV_KEY, "rail");
    else localStorage.removeItem(NAV_KEY);
  } catch {
    // Storage blocked: the choice lasts for this page only.
  }
}

let currentRail = readRail();
applyRail(currentRail);

// ---- chrome cache: the last me/nav answers, so the next page draws its chrome
// at once instead of after two requests. sessionStorage is per tab and cleared
// with it; failures (blocked storage, bad JSON) just mean no cache. ----

function readCache() {
  try {
    const v = JSON.parse(sessionStorage.getItem(CACHE_KEY));
    return v && typeof v === "object" && v.me && typeof v.me === "object" && Array.isArray(v.nav) ? v : null;
  } catch {
    return null;
  }
}

function writeCache(me, nav) {
  try {
    sessionStorage.setItem(CACHE_KEY, JSON.stringify({ me, nav }));
  } catch {
    // Storage blocked or full: the next page fetches before drawing.
  }
}

function clearCache() {
  try {
    sessionStorage.removeItem(CACHE_KEY);
  } catch {
    // Nothing stored or storage blocked.
  }
}

// startTelemetry loads the browser telemetry when /_kigumi/me says this
// user's pages send it (core's telemetry.browser), unless the browser asks
// for no tracking with Global Privacy Control. It never holds the page up
// or breaks it: any failure leaves the page without telemetry.
const startTelemetry = (me) => {
  const settings = me?.telemetry?.browser;
  if (!settings || navigator.globalPrivacyControl === true) return;
  import("/_kigumi/ui/telemetry.js").then((m) => m.start(settings)).catch(() => {});
};

// startDev has the page reload itself, and show what didn't build, while
// kigumi dev runs core.
const startDev = (me) => {
  if (me?.dev !== true) return;
  import("/_kigumi/ui/dev.js").then((m) => m.start()).catch(() => {});
};

const subOf = (me) => (me?.user && typeof me.user === "object" ? String(me.user.sub ?? "") : null);

// The shell owns the full viewport, so kit.css's centred, padded body is
// relaxed while a shell is on the page. kit.css does the same before shell.js
// loads (and reserves the chrome's space on the not-yet-defined element);
// this copy covers pages that load shell.js without kit.css.
try {
  const page = new CSSStyleSheet();
  // scroll-padding-top keeps anchors clear of the sticky top bar and tells
  // the page how much of the top the bar covers.
  page.replaceSync(
    "body:has(> kigumi-shell) { max-width: none; margin: 0; padding: 0; }" +
      "html:has(> body > kigumi-shell) { scroll-padding-top: var(--k-shell-bar, 3.5rem); }",
  );
  document.adoptedStyleSheets = [...document.adoptedStyleSheets, page];
} catch {
  // Older browsers: the chrome renders inside the padded body instead.
}

// The favicon, unless the page names its own icon. Module scripts
// run after the document is parsed, so every <link> in <head> is there.
if (!document.querySelector('link[rel~="icon" i]')) {
  document.head?.append(h("link", { rel: "icon", href: FAVICON }));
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

// copied shows a tick on a copy button for a moment, with "Copied" when the
// button has words and not only an icon, then its own content again; the toast may be under an open modal dialog.
const COPIED_FOR = 2000;
const copying = new WeakSet();
function copied(btn) {
  if (copying.has(btn)) return;
  copying.add(btn);
  const own = [...btn.childNodes];
  const tick = document.createElementNS(SVG_NS, "svg");
  tick.setAttribute("aria-hidden", "true");
  tick.setAttribute("width", "16");
  tick.setAttribute("height", "16");
  const use = document.createElementNS(SVG_NS, "use");
  use.setAttribute("href", `${ICONS}#i-check`);
  tick.append(use);
  btn.replaceChildren(tick, ...(btn.textContent.trim() ? ["Copied"] : []));
  setTimeout(() => {
    btn.replaceChildren(...own);
    copying.delete(btn);
  }, COPIED_FOR);
}

// A nav icon: the sprite symbol when known, else the label's first letter.
function navIcon(item) {
  if (ICON_NAMES.has(item.icon)) return spriteIcon(item.icon);
  return h("span", { class: "letter", "aria-hidden": "true" }, String(item.label ?? "?").charAt(0).toUpperCase() || "?");
}

// Only same-site absolute paths become links or form targets: no scheme
// ("javascript:"), and no "/" followed by "/", "\\" or an ASCII control or space,
// which browsers normalise to a network-path reference ("//host").
// avatar is the user's inline picture, else their first letter on a colour of
// their name. The catalog draws people's the same way (catalog/index.go).
function avatar(name, picture) {
  if (typeof picture === "string" && picture.startsWith("data:image/")) return h("img", { class: "avatar", src: picture, alt: "" });
  let hue = 0;
  for (const c of name) hue = (hue * 31 + c.codePointAt(0)) % 360;
  const el = h("span", { class: "avatar", "aria-hidden": "true" }, ([...name.trim()][0] ?? "").toUpperCase());
  el.style.setProperty("--hue", hue);
  return el;
}

const isPath = (p) => typeof p === "string" && /^\/(?![\/\\\x00-\x20])/.test(p);

const signInURL = (login) =>
  login + (login.includes("?") ? "&" : "?") + "next=" + encodeURIComponent(location.pathname + location.search);

async function fetchJSON(url) {
  const res = await fetch(url, { credentials: "same-origin", headers: { Accept: "application/json" } });
  if (!res.ok) throw Object.assign(new Error(`${url}: HTTP ${res.status}`), { status: res.status });
  return res.json();
}

// rowIcon draws a menu row's icon, or a blank of its size, so the labels
// line up.
const rowIcon = (name) => ICON_NAMES.has(name) ? spriteIcon(name) : GLYPHS[name] ? glyph(name) : h("span", { class: "noicon" });

// settingsItems are the sections of a signed-in person's Settings: the
// shell's General page, the plugins' account links (/_kigumi/me menu) and
// their signed-in devices. None without a Settings page.
function settingsItems(me) {
  const u = me?.user && typeof me.user === "object" ? me.user : null;
  if (!u || u.guest || !isPath(me.settings)) return [];
  const menu = Array.isArray(me.menu) ? me.menu.filter((m) => m && m.section === "account" && isPath(m.href) && typeof m.label === "string") : [];
  return [{ label: "General", href: me.settings, icon: "settings" },
    ...menu.map((m) => ({ label: m.label, href: m.href, icon: ICON_NAMES.has(m.icon) ? m.icon : "" })),
    ...(isPath(me.sessions) ? [{ label: "Signed-in devices", href: me.sessions, icon: "shield" }] : [])];
}

// settingsSection is the section of Settings pathname is in, or null: the
// one whose path it is at or below, unless an administration or help link
// of the user menu is closer, as /tokens/all is under API tokens.
function settingsSection(me, pathname) {
  const items = settingsItems(me);
  const others = Array.isArray(me?.menu) ? me.menu.filter((m) => m && m.section !== "account" && isPath(m.href)) : [];
  const here = pathname.replace(/\/+$/, "");
  let best = null;
  let bestLen = -1;
  for (const [href, item] of [...items.map((i) => [i.href, i]), ...others.map((m) => [m.href, null])]) {
    const p = href.replace(/\/+$/, "");
    if ((here === p || here.startsWith(p + "/")) && p.length > bestLen) [best, bestLen] = [item, p.length];
  }
  return best;
}

// The nav item whose path (trailing "/" trimmed) is the longest prefix of
// pathname at a segment boundary. None when a link of the user menu is closer,
// as Events, at /home/events, is not part of Home.
function currentItem(items, pathname, me) {
  const menu = Array.isArray(me?.menu) ? me.menu.filter((m) => isPath(m?.href)) : [];
  let best = null;
  let bestLen = -1;
  for (const [path, item] of [...items.map((i) => [i.path, i]), ...menu.map((m) => [m.href, null])]) {
    const p = path.replace(/\/+$/, "");
    const hit = pathname === p || pathname.startsWith(p + "/");
    if (hit && p.length > bestLen) [best, bestLen] = [item, p.length];
  }
  return best;
}

// Before a dialog opens, notes whether the page has a scrollbar: kit.css stops
// the page behind it from scrolling, and keeps the scrollbar's room if so.
function onBeforeToggle(e) {
  if (e.newState !== "open" || e.target?.localName !== "dialog" || document.querySelector("dialog:modal")) return;
  const root = document.documentElement;
  root.toggleAttribute("data-k-scrolls", root.scrollHeight > root.clientHeight);
}

const cleanNav = (n) => (Array.isArray(n) ? n.filter((i) => isPath(i?.path)) : []);

// The first path segment of p ("/auth/login" → "auth"), or null.
const firstSegment = (p) => (isPath(p) ? p.slice(1).split(/[/?#]/)[0] || null : null);

function deferred() {
  let resolve;
  const promise = new Promise((r) => { resolve = r; });
  return { promise, resolve };
}

// ---- styles ----

const STYLE = `
svg, svg * { pointer-events: none; }
:host { display: block; min-width: 0; overflow-x: clip; min-height: 100vh; min-height: 100dvh; color: var(--k-fg); background: var(--k-bg);
  font: 15px/1.6 var(--k-font); -webkit-font-smoothing: antialiased;
  /* Shared with kit.css's kigumi-shell:not(:defined) placeholder: change both together. */
  --bar: var(--k-shell-bar, 3.5rem); --side: var(--k-shell-side, 15rem); --max: var(--k-shell-max, 1200px); }
*, *::before, *::after { box-sizing: border-box; }
[hidden] { display: none !important; }
a { color: inherit; text-decoration: none; }
button { font: inherit; color: inherit; background: none; border: 1px solid transparent; border-radius: var(--k-radius); cursor: pointer; }
:focus-visible { outline: 2px solid var(--k-primary); outline-offset: 2px; }
.icon { width: 1.1rem; height: 1.1rem; flex: none; fill: none; stroke: currentColor; stroke-width: 1.8;
  stroke-linecap: round; stroke-linejoin: round; }
.skip { position: absolute; left: 0.75rem; top: -3rem; z-index: 50; padding: 0.4rem 0.8rem; border-radius: var(--k-radius);
  background: var(--k-primary); color: var(--k-primary-fg); }
.skip:focus { top: 0.6rem; }

/* The top bar takes --k-header-bg and --k-header-fg when set (colors.header);
   unset, each rule falls back to the plain look. The user menu inside it
   goes back to the page's colours. */
header { min-width: 0; position: sticky; top: 0; z-index: 30; display: flex; align-items: center; gap: 0.35rem; height: var(--bar);
  padding: 0 0.9rem; border-bottom: 1px solid var(--k-header-bg, var(--k-line)); color: var(--k-header-fg, var(--k-fg));
  background: var(--k-header-bg, color-mix(in oklab, var(--k-bg) 82%, transparent)); backdrop-filter: saturate(1.5) blur(12px); }
header :focus-visible { outline-color: var(--k-header-fg, var(--k-primary)); }
.brand { display: flex; align-items: center; gap: 0.6rem; padding: 0.25rem 0.4rem; margin-right: auto;
  border-radius: var(--k-radius); font-weight: 600; letter-spacing: -0.015em; min-width: 0; }
.brand span:last-child { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.logo { display: block; flex: none; height: var(--k-logo-height, 1.6rem); width: auto; max-width: 10rem; object-fit: contain; }
.ibtn { display: inline-grid; place-items: center; width: 2.15rem; height: 2.15rem; color: var(--k-header-fg, var(--k-muted)); }
/* Unset, both fallbacks are --k-soft, so the mix is plain --k-soft. */
.ibtn:hover, .ubtn:hover, .ubtn[aria-expanded="true"] { color: var(--k-header-fg, var(--k-fg));
  background: color-mix(in oklab, var(--k-header-fg, var(--k-soft)) 16%, var(--k-header-bg, var(--k-soft))); }
#menu-btn, #rail-btn { margin-left: -0.3rem; }
#menu-btn { display: none; }

.user { position: relative; display: flex; align-items: center; gap: 0.5rem; }
/* The left padding insets the avatar as much as .ibtn insets its icon, so
   theme, bell and avatar sit evenly apart. */
.ubtn { display: flex; align-items: center; gap: 0.5rem; height: 2.15rem; padding: 0 0.45rem 0 0.55rem;
  font-size: 0.875rem; font-weight: 500; max-width: 14rem; }
.ubtn .name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ubtn .icon { width: 0.9rem; color: var(--k-header-fg, var(--k-muted)); }
.avatar { display: grid; place-items: center; width: 1.6rem; height: 1.6rem; flex: none; border-radius: 50%;
  font-size: 0.9rem; line-height: 1; font-weight: 600; object-fit: cover;
  color: light-dark(oklch(.42 .12 var(--hue)), oklch(.86 .08 var(--hue)));
  background: light-dark(oklch(.92 .04 var(--hue)), oklch(.32 .06 var(--hue))); }
/* A capital sits high in its line: lower it to the middle. */
span.avatar { box-sizing: border-box; padding-top: .1rem; }
.pop { position: absolute; right: 0; top: calc(100% + 0.4rem); width: 17rem; padding: 0.4rem; z-index: 40; color: var(--k-fg);
  background: var(--k-surface, var(--k-bg)); border: 1px solid var(--k-line); border-radius: calc(var(--k-radius) + 2px);
  box-shadow: 0 12px 32px -8px rgb(0 0 0 / 0.22), 0 2px 6px rgb(0 0 0 / 0.06); }
.who { display: grid; gap: 0.1rem; padding: 0.55rem 0.65rem 0.65rem; overflow-wrap: anywhere; }
.who strong { font-weight: 600; font-size: 0.9rem; }
.who .muted { color: var(--k-muted); font-size: 0.8rem; }
.chips { display: flex; flex-wrap: wrap; gap: 0.3rem; margin-top: 0.45rem; }
.chip { padding: 0 0.5rem; font-size: 0.72rem; line-height: 1.6; color: var(--k-secondary-fg, var(--k-muted));
  background: var(--k-secondary, var(--k-soft)); border: 1px solid var(--k-secondary, var(--k-line)); border-radius: 999px; }
.pop :focus-visible { outline-color: var(--k-primary); }
.pop form { margin: 0; }
.pop .acts { padding-top: 0.35rem; border-top: 1px solid var(--k-line); }
.pop .acts form { padding-top: 0; border-top: 0; }
.pop .acts:first-child { padding-top: 0; border-top: 0; }
.pop .acts a, .pop .acts button { display: block; width: 100%; text-align: left; padding: 0.42rem 0.65rem; font-size: 0.875rem; }
.pop .acts a { color: inherit; text-decoration: none; }
.pop .acts a:hover, .pop .acts button:hover { background: var(--k-soft); }
.pop .acts:not(:has(> :not([hidden]))) { display: none; }
.pop .acts .ic { display: flex; align-items: center; gap: 0.55rem; }
.pop .acts .ic > svg, .pop .acts .ic > .noicon { width: 1rem; height: 1rem; flex: none; color: var(--k-muted); }
.pop .sect { padding: 0.35rem 0.65rem 0.15rem; font-size: 0.72rem; font-weight: 600; letter-spacing: 0.04em;
  text-transform: uppercase; color: var(--k-muted); }
.hitems { display: flex; align-items: center; gap: 0.35rem; }
.hitems:empty { display: none; }
.bell { position: relative; margin-right: 0.35rem; }
.bell > .ibtn { position: relative; }
/* The badge starts at the bell's top right and grows rightward, so "99+"
   leaves the bell in view. */
.badge { position: absolute; top: 0.05rem; left: calc(50% + 0.1rem); min-width: 1.05rem; height: 1.05rem; padding: 0 0.28rem; border-radius: 999px;
  font-size: 0.66rem; font-weight: 600; line-height: 1.05rem; text-align: center; --fill: var(--k-danger);
  box-shadow: 0 0 0 2px var(--k-header-bg, var(--k-bg)); }
/* A top bar item's badge.v1 badge sits where the bell's count does, filled
   in its tone. */
.hitems .ibtn { position: relative; }
.hitems .ibtn > .k-badge { position: absolute; top: 0.05rem; left: calc(50% + 0.1rem); min-width: 1.05rem; height: 1.05rem; padding: 0 0.28rem;
  border-radius: 999px; font-size: 0.66rem; font-weight: 600; line-height: 1.05rem; text-align: center; font-variant-numeric: tabular-nums;
  --fill: var(--tone, var(--k-muted)); box-shadow: 0 0 0 2px var(--k-header-bg, var(--k-bg)); }
/* Their text is black or white, whichever is readable on the colour, which
   may be the brand's. Older browsers go by the theme. */
.badge, .hitems .ibtn > .k-badge { color: var(--k-danger-fg); background: var(--fill); }
@supports (color: oklch(from red l c h)) {
  .badge, .hitems .ibtn > .k-badge { color: oklch(from var(--fill) clamp(0, (0.6 - l) * 1000, 1) 0 0); }
}
.hitems .k-tone-info { --tone: var(--k-info); } .hitems .k-tone-ok { --tone: var(--k-ok); }
.hitems .k-tone-warning { --tone: var(--k-warning-fill); } .hitems .k-tone-danger { --tone: var(--k-danger); }
.hitems .k-sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
.inbox { width: 23rem; padding: 0; }
.inbox .ihead { display: flex; align-items: center; justify-content: space-between; gap: 0.5rem; padding: 0.6rem 0.75rem;
  border-bottom: 1px solid var(--k-line); font-size: 0.9rem; font-weight: 600; }
.inbox .ihead button { padding: 0.1rem 0.4rem; font-size: 0.8rem; font-weight: 500; color: var(--k-primary); }
.inbox .ihead button:hover { background: var(--k-soft); }
.inbox ul { list-style: none; margin: 0; padding: 0.3rem; max-height: min(26rem, 65dvh); overflow-y: auto; }
.inbox li { display: grid; grid-template-columns: 0.5rem minmax(0, 1fr) auto; gap: 0.55rem; align-items: start; padding: 0.45rem 0.5rem;
  border-radius: max(0px, var(--k-radius, 8px) - 2px); }
.inbox li:hover, .inbox li:focus-within { background: var(--k-soft); }
.inbox .dot { width: 0.5rem; height: 0.5rem; margin-top: 0.45rem; border-radius: 50%; }
.inbox .unread .dot { background: var(--k-primary); }
.inbox .unread.warning .dot { background: var(--k-warning-fill); }
.inbox .unread.danger .dot { background: var(--k-danger); }
.inbox .read.warning .dot { box-shadow: inset 0 0 0 1.5px var(--k-warning); }
.inbox .read.danger .dot { box-shadow: inset 0 0 0 1.5px var(--k-danger); }
.inbox .t { display: block; width: 100%; padding: 0; border: 0; text-align: left; font-size: 0.875rem; line-height: 1.4; overflow-wrap: anywhere; }
.inbox .unread .t { font-weight: 600; }
.inbox .read .t { color: var(--k-muted); }
.inbox .m { display: block; margin-top: 0.15rem; font-size: 0.75rem; color: var(--k-muted); }
.inbox .ia { display: flex; gap: 0.1rem; }
.inbox .ia button { display: grid; place-items: center; width: 1.75rem; height: 1.75rem; color: var(--k-muted); }
.inbox .ia button:hover { color: var(--k-fg); background: var(--k-bg); }
.inbox .ia .icon { width: 0.95rem; height: 0.95rem; }
@media (hover: hover) { .inbox li:not(:hover, :focus-within) .ia { visibility: hidden; } }
.inbox .none { margin: 0; padding: 1.4rem 0.75rem; text-align: center; font-size: 0.875rem; color: var(--k-muted); }
.inbox .ifoot { display: block; padding: 0.55rem; border-top: 1px solid var(--k-line); text-align: center; font-size: 0.85rem; color: var(--k-primary); }
.inbox .ifoot:hover { background: var(--k-soft); }
.signin { padding: 0.3rem 0.8rem; font-size: 0.875rem; font-weight: 500; border-radius: var(--k-radius);
  color: var(--k-primary-fg); background: var(--k-primary); }
.signin:hover { filter: brightness(1.1); }
.guest { font-size: 0.8rem; color: var(--k-header-fg, var(--k-muted)); }

.frame { display: grid; min-width: 0; grid-template-columns: var(--side) minmax(0, 1fr); transition: grid-template-columns 0.18s ease; }
nav { position: sticky; top: var(--bar); align-self: start; height: calc(100dvh - var(--bar)); overflow-y: auto;
  display: flex; flex-direction: column; gap: 1px; padding: 0.85rem 0.6rem; border-right: 1px solid var(--k-line); }
nav a { display: flex; align-items: center; gap: 0.65rem; padding: 0.4rem 0.6rem; border-radius: max(0px, var(--k-radius, 8px) - 2px);
  color: var(--k-muted); font-size: 0.875rem; font-weight: 500; }
nav a:hover { color: var(--k-fg); background: var(--k-soft); }
nav a[aria-current="page"] { color: var(--k-fg); background: var(--k-soft); }
nav a[aria-current="page"] .icon, nav a[aria-current="page"] .letter { color: var(--k-primary); }
nav a .label { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
/* A badge.v1 badge beside an entry: a count or a short word, in its tone. */
nav a .k-badge { flex: none; position: relative; min-width: 1.25rem; padding: 0 0.4rem; border-radius: 999px; text-align: center;
  font-size: 0.7rem; font-weight: 600; line-height: 1.25rem; font-variant-numeric: tabular-nums;
  color: var(--k-secondary-fg, var(--k-muted)); background: var(--k-secondary, var(--k-soft)); }
nav a .k-badge:is(.k-tone-info, .k-tone-ok, .k-tone-warning, .k-tone-danger) { color: color-mix(in oklab, var(--tone) 78%, var(--k-fg));
  background: color-mix(in oklab, var(--tone) 12%, var(--k-surface)); }
nav a .k-tone-info { --tone: var(--k-info); } nav a .k-tone-ok { --tone: var(--k-ok); }
nav a .k-tone-warning { --tone: var(--k-warning); } nav a .k-tone-danger { --tone: var(--k-danger); }
nav .k-sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
/* Core's version, at the foot of the sidebar, for who core tells it. */
nav .ver { margin: auto 0 0; padding: 0.75rem 0.6rem 0; font-size: 0.75rem; color: var(--k-muted);
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.letter { display: grid; place-items: center; width: 1.1rem; height: 1.1rem; flex: none; border-radius: 4px;
  font-size: 0.65rem; font-weight: 700; border: 1.5px solid currentColor; }
.scrim { display: none; }
/* The rail, on wide screens only (the phone drawer always shows labels).
   Nothing moves: the rail is exactly as wide as the icons' padding
   (--k-shell-side in kit.css), so as the column narrows the labels are
   clipped and fade, and the icons stay put. Labels stay for screen readers
   and show as tooltips. */
@media (min-width: 768px) {
  nav { overflow-x: hidden; }
  nav a .label { transition: opacity 0.15s ease; }
  .rail nav a .label, .rail nav .ver { opacity: 0; }
  /* In the rail a badge is a dot on its icon. */
  .rail nav a { position: relative; }
  .rail nav a .k-badge { position: absolute; top: 0.2rem; left: 1.45rem; min-width: 0; width: 0.5rem; height: 0.5rem; padding: 0;
    font-size: 0; background: var(--tone, var(--k-muted)); }
  .rail nav a .k-badge.k-tone-warning { background: var(--k-warning-fill); }
}
main { width: 100%; max-width: var(--max); margin: 0 auto; padding: 2rem 2.5rem 4rem; outline: none; min-width: 0; }
/* main takes focus from the skip link, or a click on the page, never from
   Tab: no ring, even once a key (scrolling) makes the focus "visible". */
main:focus-visible { outline: none; }
.banner { display: flex; gap: 0.6rem; align-items: center; margin: 0 0 1.25rem; padding: 0.65rem 0.9rem; font-size: 0.875rem;
  color: var(--k-fg); background: color-mix(in oklab, var(--k-danger) 7%, var(--k-surface, var(--k-bg)));
  border: 1px solid color-mix(in oklab, var(--k-danger) 30%, var(--k-line)); border-radius: var(--k-radius); }
.banner::before { content: ""; width: 0.5rem; height: 0.5rem; flex: none; border-radius: 50%; background: var(--k-danger); }

.toasts { position: fixed; right: 1rem; bottom: 1rem; z-index: 60; display: grid; gap: 0.5rem; justify-items: end; }
.toast { display: flex; align-items: center; gap: 0.6rem; max-width: 24rem; padding: 0.65rem 0.95rem; font-size: 0.875rem;
  background: var(--k-surface, var(--k-bg)); border: 1px solid var(--k-line); border-radius: var(--k-radius);
  box-shadow: 0 10px 28px -10px rgb(0 0 0 / 0.3); animation: rise 0.18s ease-out; }
.toast::before { content: ""; width: 0.5rem; height: 0.5rem; flex: none; border-radius: 50%; background: var(--k-primary); }
.toast.ok::before { background: var(--k-ok); }
.toast.warning::before { background: var(--k-warning-fill); }
.toast.error::before { background: var(--k-danger); }
.toast.popup .msg { min-width: 0; overflow-wrap: anywhere; }
.toast.popup a { flex: none; font-weight: 600; color: var(--k-primary); text-decoration: none; }
.toast.popup a:hover { text-decoration: underline; }
.toast.popup .x { flex: none; display: inline-grid; place-items: center; width: 1.4rem; height: 1.4rem; margin-right: -0.35rem;
  color: var(--k-muted); background: none; border: 0; border-radius: 4px; cursor: pointer; }
.toast.popup .x:hover { color: var(--k-fg); }
.toast.popup .x svg { width: 0.9rem; height: 0.9rem; }
@keyframes rise { from { opacity: 0; transform: translateY(6px); } }

/* A Settings section: its sections down the side, the page beside them. */
main.settings { display: grid; grid-template-columns: 14rem minmax(0, 1fr); column-gap: 2.5rem; align-items: start; }
main.settings > .banner { grid-column: 1 / -1; }
main.settings > slot { display: block; min-width: 0; }
.snav { position: sticky; top: calc(var(--bar) + 2rem); display: grid; gap: 0.1rem; font-size: 0.875rem; }
.snav[hidden] { display: none; }
.snav .stitle { margin: 0 0 0.5rem; padding: 0 0.6rem; font-size: 0.75rem; font-weight: 600; letter-spacing: 0.04em; text-transform: uppercase; color: var(--k-muted); }
.snav a { display: flex; align-items: center; gap: 0.55rem; padding: 0.4rem 0.6rem; border-radius: max(0px, var(--k-radius, 8px) - 2px);
  color: var(--k-muted); text-decoration: none; }
.snav a:hover { color: var(--k-fg); background: var(--k-soft); }
.snav a[aria-current="page"] { color: var(--k-fg); background: var(--k-soft); font-weight: 500; }
.snav a[aria-current="page"] .icon { color: var(--k-primary); }
.snav a > svg, .snav a > .noicon { width: 1rem; height: 1rem; flex: none; }
:host([bare]) main { display: grid; place-items: center; min-height: calc(100dvh - var(--bar)); max-width: none; padding: 2rem 1rem; }
.card { width: min(100%, 26rem); padding: 2rem; background: var(--k-surface, var(--k-bg)); border: 1px solid var(--k-line);
  border-radius: calc(var(--k-radius) + 4px); box-shadow: 0 1px 2px rgb(0 0 0 / 0.04), 0 16px 40px -20px rgb(0 0 0 / 0.18); }

@media (max-width: 767.98px) {
  #menu-btn { display: inline-grid; }
  #rail-btn { display: none; }
  .frame { display: block; min-width: 0; }
  nav { position: fixed; z-index: 35; left: 0; top: var(--bar); bottom: 0; width: min(18rem, 85vw); height: auto;
    background: var(--k-bg); transform: translateX(-100%); visibility: hidden;
    transition: transform 0.2s ease, visibility 0s linear 0.2s; }
  .open nav { transform: none; visibility: visible; transition: transform 0.2s ease; box-shadow: 0 0 40px rgb(0 0 0 / 0.25); }
  .open .scrim { display: block; position: fixed; inset: var(--bar) 0 0; z-index: 34; background: rgb(0 0 0 / 0.35); }
  main { padding: 1.25rem 1rem 3rem; }
  main.settings { display: block; }
  .snav { position: static; display: flex; gap: 0.25rem; margin: 0 -1rem 1.25rem; padding: 0 1rem 0.5rem; overflow-x: auto;
    scrollbar-width: none; border-bottom: 1px solid var(--k-line); }
  .snav .stitle { display: none; }
  .snav a { white-space: nowrap; }
  .ubtn .name, .ubtn > .icon { display: none; }
  .inbox { position: fixed; left: 0.75rem; right: 0.75rem; top: calc(var(--bar) + 0.4rem); width: auto; }
  .logo { max-width: 7rem; }
}
@media (prefers-reduced-motion: reduce) { * { transition: none !important; animation: none !important; } }
`;

// ---- the element ----

// ---- live events: core's event hub, one stream per browser ----

// The tab holding EVENTS_LOCK leads: it keeps the one stream of core's
// event hub open (GET /_kigumi/events, the browser-visible events
// addressed to this user, without data) and passes each event to every
// tab on EVENTS_CHANNEL; when it closes, another tab takes the lock and
// the stream over. An event only says that something changed: listeners
// ask for it as they would anyway. relist tells them they may have missed
// some (a new stream, or one core could not resume), so they reload what
// they show. Pages keep a slow poll as a safety net while live, and their
// usual one while not.
const EVENTS_URL = "/_kigumi/events?watch=true";
const EVENTS_LOCK = "kigumi.events";
const EVENTS_CHANNEL = "kigumi.events";
// A stream core refused (signed out, too many open) is tried again after
// EVENTS_RETRY, doubling up to EVENTS_RETRY_MAX.
const EVENTS_RETRY = 30000;
const EVENTS_RETRY_MAX = 300000;

class LiveEvents {
  #listeners = new Map(); // type or "*" -> Set of functions
  #live = false;
  #started = false;
  #chan = typeof BroadcastChannel === "function" ? new BroadcastChannel(EVENTS_CHANNEL) : null;
  #leading = false;

  constructor() {
    this.#chan?.addEventListener("message", (e) => this.#hear(e.data, false));
  }

  /** Whether events arrive now, in this tab. */
  get live() { return this.#live; }

  /** Calls fn with each event of type ("*" for all), and with
   * {type: "relist", relist: true} when some may have been missed.
   * Answers a function that stops it. */
  on(type, fn) {
    if (typeof type !== "string" || typeof fn !== "function") return () => {};
    if (!this.#listeners.has(type)) this.#listeners.set(type, new Set());
    this.#listeners.get(type).add(fn);
    return () => this.#listeners.get(type)?.delete(fn);
  }

  // start joins the browser's stream, leading it when no tab does.
  start() {
    if (this.#started || typeof EventSource !== "function") return;
    this.#started = true;
    if (this.#chan) this.#chan.postMessage({ kind: "hello" });
    if (navigator.locks?.request) navigator.locks.request(EVENTS_LOCK, () => this.#lead());
    else this.#lead();
  }

  // #lead holds the stream for as long as the tab lives: the lock is
  // released only when it closes.
  #lead() {
    this.#leading = true;
    let retry = EVENTS_RETRY;
    let fresh = true; // the next ready follows a gap: tell listeners to relist
    const open = () => {
      const src = new EventSource(EVENTS_URL);
      src.addEventListener("ready", (e) => {
        let relist = fresh;
        try { relist = relist || JSON.parse(e.data).relist === true; } catch {}
        fresh = false;
        retry = EVENTS_RETRY;
        this.#post({ kind: "status", live: true });
        if (relist) this.#post({ kind: "relist" });
      });
      src.onmessage = (e) => {
        try {
          const ev = JSON.parse(e.data);
          if (ev && typeof ev.type === "string") this.#post({ kind: "event", event: ev });
        } catch {}
      };
      src.onerror = () => {
        // CONNECTING: the browser reconnects by itself, resuming from the
        // last event it had. CLOSED: core refused; try again later, afresh.
        if (src.readyState !== EventSource.CLOSED) return;
        this.#post({ kind: "status", live: false });
        fresh = true;
        setTimeout(open, retry);
        retry = Math.min(retry * 2, EVENTS_RETRY_MAX);
      };
    };
    open();
    return new Promise(() => {});
  }

  // #post tells every tab, this one included.
  #post(msg) {
    this.#chan?.postMessage(msg);
    this.#hear(msg, true);
  }

  #hear(msg, own) {
    if (!msg || typeof msg !== "object") return;
    switch (msg.kind) {
      case "hello":
        // A new tab asks how things are.
        if (this.#leading && !own) this.#chan?.postMessage({ kind: "status", live: this.#live });
        return;
      case "status":
        if (this.#live === (msg.live === true)) return;
        this.#live = msg.live === true;
        this.#emit("status", { type: "status", live: this.#live });
        return;
      case "relist":
        this.#emit("*", { type: "relist", relist: true }, true);
        return;
      case "event":
        if (msg.event && typeof msg.event.type === "string") this.#emit(msg.event.type, msg.event);
    }
  }

  // #emit calls type's listeners and, but for status, everyone's ("*");
  // with all, every listener of every type once.
  #emit(type, ev, all = false) {
    const fns = new Set();
    for (const [t, set] of this.#listeners) {
      if (all || t === type || (t === "*" && type !== "status")) for (const fn of set) fns.add(fn);
    }
    for (const fn of fns) {
      try { fn(ev); } catch (err) { console.error(err); }
    }
  }
}

const liveEvents = new LiveEvents();

// ---- the bell: a header item whose panel is inbox.v1 ----

// INBOX_EVENT is fired on the document when the bell or a page changes the
// inbox; detail.source ("shell" or a page's own name) says who, so neither
// reloads for its own change.
const INBOX_EVENT = "kigumi:inbox-changed";
// The sidebar's and top bar's badge.v1 badges (/_kigumi/nav's and
// /_kigumi/me header's badge), about the user.
const navBadges = new Badges(liveEvents);
const headerBadges = new Badges(liveEvents);

// labelled names a top bar item el: its label, read out before a badge.v1
// badge's (item.badge), which then rides on el as data-badge; without one,
// its aria-label.
function labelled(el, item) {
  const ref = badgeRef(item.badge);
  if (!ref) {
    el.setAttribute("aria-label", item.label);
    return;
  }
  el.dataset.badge = ref;
  el.append(h("span", { class: "k-sr" }, item.label));
}

const INBOX_API = "/api/_cap/inbox.v1/inbox";
const INBOX_LIMIT = 8;
const INBOX_POLL = 60000;
// INBOX_POLL_LIVE is how often the bell asks anyway while the provider's
// inbox.changed events arrive, in case one was lost.
const INBOX_POLL_LIVE = 300000;
// POPPED is where the bell keeps the notifications it has popped up, in
// every tab, so each pops up once; for the visit only where storage is
// refused.
const POPPED = "kigumi.inbox-popped";
let poppedHere = [];
function popped() {
  try {
    const v = JSON.parse(localStorage.getItem(POPPED) ?? "[]");
    return Array.isArray(v) ? v.filter((id) => typeof id === "string") : [];
  } catch {
    return poppedHere;
  }
}
function setPopped(ids) {
  poppedHere = ids;
  try {
    localStorage.setItem(POPPED, JSON.stringify(ids));
  } catch {}
}
// inboxLock runs f with no other tab deciding what to pop up, where the
// browser has locks.
const inboxLock = (f) => (navigator.locks?.request ? navigator.locks.request("kigumi.inbox-popups", f) : f());

// Desktop notifications: the browser's own, for what would pop up, while a
// kigumi tab is open but none is in view: focused, so a window behind
// another app is not. The user turns them on per browser (DESKTOP), which
// asks the browser's permission. A tab in view says so (SEEN_AT: its id
// and the time), and while another has lately, the others leave the news
// to its pop-ups.
const DESKTOP = "kigumi.desktop-notifications";
const SEEN_AT = "kigumi.inbox-in-view";
const IN_VIEW_FOR = INBOX_POLL + 10000;
const canDesktop = typeof Notification === "function";
function store(key, value) {
  try {
    if (value == null) localStorage.removeItem(key);
    else localStorage.setItem(key, value);
  } catch {}
}
function stored(key) {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}
const TAB = Math.random().toString(36).slice(2);
// clip shortens text for a desktop notification, which shows a few lines.
const clip = (text) => (typeof text !== "string" ? "" : text.length > 200 ? text.slice(0, 199).trimEnd() + "…" : text);
const desktopOn = () => canDesktop && Notification.permission === "granted" && stored(DESKTOP) === "on";
function inView(yes) {
  if (yes) store(SEEN_AT, `${TAB} ${Date.now()}`);
  else if (stored(SEEN_AT)?.startsWith(`${TAB} `)) store(SEEN_AT, null);
}
const visible = () => document.visibilityState === "visible";
const focused = () => visible() && document.hasFocus();
const anotherInView = () => elsewhere(stored(SEEN_AT), TAB, Date.now(), IN_VIEW_FOR);
const desktopNotifications = {
  // state is "on", "off", "denied" (the browser blocks them for the site)
  // or "unsupported".
  get state() {
    if (!canDesktop) return "unsupported";
    if (Notification.permission === "denied") return "denied";
    return desktopOn() ? "on" : "off";
  },
  // enable asks the browser's permission, from a click, and answers state.
  async enable() {
    if (!canDesktop) return "unsupported";
    const p = Notification.permission === "default" ? await Notification.requestPermission() : Notification.permission;
    if (p === "granted") store(DESKTOP, "on");
    return this.state;
  },
  disable() {
    store(DESKTOP, null);
    return this.state;
  },
};
const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

function ago(at) {
  const s = (new Date(at).getTime() - Date.now()) / 1000;
  if (!Number.isFinite(s)) return "";
  if (Math.abs(s) < 60) return "Just now";
  const [unit, size] = [["year", 31536000], ["month", 2592000], ["day", 86400], ["hour", 3600], ["minute", 60]].find(([, n]) => Math.abs(s) >= n);
  return rtf.format(Math.round(s / size), unit);
}

// when is a notification's time as ago says it, the date and time on hover,
// as the notifications page shows it.
const whenFormat = formatter({ dateStyle: "medium", timeStyle: "short" });
function when(at) {
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return "";
  return h("time", { datetime: d.toISOString(), title: whenFormat.format(d) }, ago(at));
}

// sentTo says which group a notification reached the user through, as
// "to dev"; "" when it named them, or for a reason this shell does not know.
function sentTo(n) {
  const ref = n.reason?.type === "group" && typeof n.reason.ref === "string" ? n.reason.ref : "";
  return ref ? `to ${ref.replace(/^group:(default\/)?/, "")}` : "";
}

// Bell shows how many notifications are unread and, when opened, the latest
// to open, mark read or dismiss. Without an inbox.v1 provider for this user
// (404, 403) it becomes the item's plain link.
// dot marks a notification: filled while unread, a ring once read when it
// is a warning or danger, in its severity's colour, saying so on hover.
const SEVERITY_LABEL = { info: "Info", warning: "Warning", danger: "Danger" };
function dot(read, sev) {
  const says = read ? (sev === "info" ? "" : SEVERITY_LABEL[sev]) : `Unread · ${SEVERITY_LABEL[sev]}`;
  return says ? h("span", { class: "dot", role: "img", title: says, "aria-label": says }) : h("span", { class: "dot", "aria-hidden": "true" });
}

class Bell {
  #hooks; // {opening(bell), notify(message, level), popup({text, tone, href, onopen})} from the shell
  #item;
  #link;
  #data = null;
  #timer = 0;
  #soon = 0;
  #asked = 0; // when the bell last asked for the inbox
  #offEvents = [];
  #onVisible = () => {
    inView(focused());
    if (visible() || (desktopOn() && !anotherInView())) this.refresh();
  };
  // #onTick runs every INBOX_POLL: it keeps this tab's in-view mark fresh
  // and asks for the inbox, only every INBOX_POLL_LIVE while live.
  #onTick = () => {
    if (liveEvents.live && Date.now() - this.#asked < INBOX_POLL_LIVE - 1000) inView(focused());
    else this.#onVisible();
  };
  // #onEvent asks soon after the inbox changed (or may have), once for a
  // burst.
  #onEvent = () => {
    clearTimeout(this.#soon);
    this.#soon = setTimeout(this.#onVisible, 200);
  };
  #onFocus = () => inView(focused());
  #onChanged = (e) => {
    if (this.btn.dataset.badge) headerBadges.refresh();
    if (e.detail?.source !== "shell") this.refresh();
  };

  constructor(item, link, hooks) {
    this.#hooks = hooks;
    this.#item = item;
    this.#link = link;
    this.btn = h("button", { class: "ibtn", type: "button", "aria-expanded": "false", "aria-controls": "inbox-menu",
      title: item.label, onclick: () => this.open(this.pop.hidden) }, navIcon(item));
    labelled(this.btn, item);
    // A bell with a badge.v1 badge shows that (headerBadges); one without,
    // from an older provider, the inbox's unread count.
    this.badge = h("span", { class: "badge", "aria-hidden": "true", hidden: true });
    if (!this.btn.dataset.badge) this.btn.append(this.badge);
    this.pop = h("div", { class: "pop inbox", id: "inbox-menu", hidden: true });
    this.el = h("div", { class: "bell" }, this.btn, this.pop);
    this.#timer = setInterval(this.#onTick, INBOX_POLL);
    // The inbox.v1 provider publishes <plugin>.inbox.changed.v1 to the
    // user whenever their inbox changes.
    if (typeof item.plugin === "string") this.#offEvents.push(liveEvents.on(`${item.plugin}.inbox.changed.v1`, this.#onEvent));
    document.addEventListener("visibilitychange", this.#onVisible);
    addEventListener("focus", this.#onFocus);
    addEventListener("blur", this.#onFocus);
    document.addEventListener(INBOX_EVENT, this.#onChanged);
    this.refresh();
  }

  stop() {
    clearInterval(this.#timer);
    clearTimeout(this.#soon);
    for (const off of this.#offEvents) off();
    document.removeEventListener("visibilitychange", this.#onVisible);
    removeEventListener("focus", this.#onFocus);
    removeEventListener("blur", this.#onFocus);
    document.removeEventListener(INBOX_EVENT, this.#onChanged);
  }

  get isOpen() { return !this.pop.hidden; }

  open(open) {
    if (open) this.#hooks.opening(this);
    this.pop.hidden = !open;
    this.btn.setAttribute("aria-expanded", String(open));
    if (open) {
      this.#draw();
      this.refresh();
    }
  }

  async refresh() {
    this.#asked = Date.now();
    try {
      this.#show(await fetchJSON(`${INBOX_API}?limit=${INBOX_LIMIT}&timezone=${encodeURIComponent(timeZone)}`));
    } catch (err) {
      if (err.status === 403 || err.status === 404) {
        this.stop();
        this.el.replaceWith(this.#link);
      }
      // Anything else (the provider is down): keep what is shown and try
      // again on the next poll.
    }
  }

  #show(data) {
    if (!data || typeof data !== "object") return;
    const items = Array.isArray(data.items) ? data.items.filter((n) => n && typeof n.id === "string" && typeof n.title === "string") : [];
    this.#data = { unread: Number.isInteger(data.unread) ? data.unread : 0, items, page: isPath(data.page) ? data.page : this.#link.getAttribute("href") };
    const n = this.#data.unread;
    if (!this.btn.dataset.badge) {
      this.badge.textContent = n > 99 ? "99+" : String(n);
      this.badge.hidden = n <= 0;
      this.btn.setAttribute("aria-label", n > 0 ? `${this.#item.label}, ${n} unread` : this.#item.label);
    }
    if (this.isOpen) this.#draw();
    this.#popup(items, data.popups);
  }

  // #popup pops up what is new, as the user chose (inbox.v1's popups):
  // on the page while it is focused, else on the desktop when the user
  // turned that on and no kigumi tab is in view (popups.js where); one
  // for several.
  #popup(items, choice) {
    const here = focused();
    inView(here);
    const to = where({ focused: here, visible: visible(), desktop: desktopOn(), elsewhere: anotherInView() });
    if (!to) return;
    inboxLock(() => {
      const { seen, show } = fresh(items, choice, popped(), Date.now());
      setPopped(seen);
      if (!show.length) return;
      const s = summary(show, choice);
      const n = s.item;
      const opens = n && isPath(n.link);
      if (to === "desktop") return this.#desktop(s, n, opens);
      this.#hooks.popup({ text: s.text, tone: s.tone, href: opens ? n.link : this.#data.page, onopen: opens ? (e) => this.#go(e, n) : null });
    });
  }


  // #desktop shows s as a desktop notification; clicking it brings this
  // tab forward and opens the notification, marking it read, or the inbox.
  #desktop(s, n, opens) {
    const note = new Notification(s.text, {
      body: clip(n?.body) || TITLE,
      tag: n ? `kigumi-${n.id}` : "kigumi-inbox",
      icon: FAVICON,
    });
    note.onclick = async () => {
      window.focus();
      note.close();
      if (!opens) return location.assign(this.#data.page);
      if (!n.read) await this.#act("read", { ids: [n.id] });
      location.assign(n.link);
    };
  }

  #draw() {
    const d = this.#data;
    if (!d) {
      this.pop.replaceChildren(h("p", { class: "none" }, "Loading…"));
      return;
    }
    const head = h("div", { class: "ihead" }, h("span", {}, this.#item.label),
      d.unread > 0 ? h("button", { type: "button", onclick: () => this.#act("read", { all: true }) }, "Mark all read") : null);
    const rows = d.items.map((n) => {
      const sev = ["info", "warning", "danger"].includes(n.severity) ? n.severity : "info";
      const title = isPath(n.link)
        ? h("a", { class: "t", href: n.link, onclick: (e) => this.#go(e, n) }, n.title)
        : h("span", { class: "t" }, n.title);
      return h("li", { class: `${n.read ? "read" : "unread"} ${sev}` },
        dot(n.read, sev),
        h("div", {}, title, h("span", { class: "m" }, when(n.at),
          ...[typeof n.plugin === "string" ? n.plugin : "", sentTo(n)].filter(Boolean).map((t) => ` · ${t}`))),
        h("div", { class: "ia" },
          n.read ? null : h("button", { type: "button", title: "Mark read", "aria-label": `Mark read: ${n.title}`,
            onclick: () => this.#act("read", { ids: [n.id] }) }, spriteIcon("check")),
          h("button", { type: "button", title: "Dismiss", "aria-label": `Dismiss: ${n.title}`,
            onclick: () => this.#act("dismiss", { ids: [n.id] }) }, glyph("close"))));
    });
    const list = rows.length ? h("ul", {}, ...rows) : h("p", { class: "none" }, "No notifications");
    this.pop.replaceChildren(head, list, h("a", { class: "ifoot", href: d.page }, "See all notifications"));
  }

  // #act marks read or dismisses, then shows the inbox again and tells the
  // page, which may list the same notifications.
  async #act(what, body) {
    try {
      const res = await fetch(`${INBOX_API}/${what}`, { method: "POST", credentials: "same-origin",
        headers: { Accept: "application/json", "Content-Type": "application/json" }, body: JSON.stringify(body) });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
    } catch {
      this.#hooks.notify(what === "read" ? "Could not mark it read." : "Could not dismiss it.", "error");
      return;
    }
    document.dispatchEvent(new CustomEvent(INBOX_EVENT, { detail: { source: "shell" } }));
    await this.refresh();
  }

  // Opening a notification marks it read first, unless a modifier key asks
  // for a new tab, where the page stays as it is.
  async #go(e, n) {
    if (n.read || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    await this.#act("read", { ids: [n.id] });
    location.assign(n.link);
  }
}

// Speculation rules are per document; one set is enough for any number of shells.
let speculated = false;

class KigumiShell extends HTMLElement {
  static icons = ICON_NAMES;

  #me = deferred();
  #nav = deferred();
  #user;
  #items;
  #root = null; // shadow root parts, set on first render
  #bell = null;
  #started = false;
  #shown = { me: null, nav: null }; // JSON of the me/nav data the chrome currently shows
  #sub = null; // the user's ref, which their global badges' events are about
  #prefsKept = false; // core keeps this user's preferences (the fresh me had them)
  #onKey = (e) => this.#key(e);
  #onClick = (e) => { this.#outside(e); this.#pageClick(e); };
  #onChange = (e) => this.#pageChange(e);
  #onToggle = (e) => this.#pageToggle(e);
  // The device's setting changed: the page follows it while no theme is
  // chosen, at once, as for a chosen one.
  #onScheme = () => {
    if (currentTheme === "system") stillColors(() => {});
    this.#syncTheme();
  };

  constructor() {
    super();
    // Created here so pages can await them before the element connects.
    // Both always come from the fresh requests, never from the chrome cache.
    this.#user = this.#me.promise.then((m) => m?.user ?? null, () => null);
    this.#items = this.#nav.promise.then(cleanNav, () => []);
  }

  /** Promise of the signed-in user ({sub, name?, email?, groups, guest}) or null. */
  get user() { return this.#user; }
  /** Promise of the nav items [{label, icon, order, path}], [] when unavailable. */
  get nav() { return this.#items; }

  /** "system", "light" or "dark"; setting it saves and applies the choice. */
  get theme() { return currentTheme; }

  /** Desktop notifications in this browser: state, enable() (from a
   * click), disable(). */
  get desktopNotifications() { return desktopNotifications; }

  /** Live events from core's event hub: on(type, fn) answers a function
   * that stops it; live says whether they arrive now. */
  get events() { return liveEvents; }
  set theme(value) {
    setTheme(value);
    this.#syncTheme();
    if (this.#prefsKept) this.#saveTheme();
  }

  /** Saves the signed-in person's preferences with core, the fields given
   * changed and the rest as they are now ("" clears one): {timezone,
   * theme}. Resolves to the preferences saved, applies the theme, and
   * reloads the page when the time zone changed. Rejects with the reason
   * when they can't be saved, such as when core keeps no sessions. */
  async savePreferences(change) {
    const me = await fetchJSON("/_kigumi/me"); // now, not as this page found it
    const sub = subOf(me);
    if (!sub || !me.preferences || typeof me.preferences !== "object") throw new Error("preferences aren't kept for you here");
    const body = {};
    for (const [k, v] of Object.entries({ ...me.preferences, ...change })) if (typeof v === "string" && v) body[k] = v;
    const res = await fetch("/_kigumi/me/preferences", { method: "PUT", credentials: "same-origin",
      headers: { "Content-Type": "application/json", Accept: "application/json" }, body: JSON.stringify(body) });
    const answer = await res.json().catch(() => null);
    if (!res.ok) throw new Error(answer?.error?.message || `status ${res.status}`);
    const saved = answer?.preferences ?? body;
    clearCache();
    markThemeSaved(sub);
    if ((saved.theme || "system") !== currentTheme) {
      setTheme(saved.theme || "system");
      this.#syncTheme();
    }
    if (rememberZone(saved.timezone ?? "")) location.reload();
    return saved;
  }

  // Saves the theme chosen here with core, so the person's other browsers
  // follow; it applies here whatever happens.
  #saveTheme() {
    this.savePreferences({ theme: currentTheme === "system" ? "" : currentTheme }).catch((e) =>
      this.notify(`Couldn't save your theme: ${e.message}. It applies in this browser only.`, "warning"));
  }

  connectedCallback() {
    document.addEventListener("keydown", this.#onKey);
    document.addEventListener("click", this.#onClick);
    document.addEventListener("change", this.#onChange);
    document.addEventListener("toggle", this.#onToggle, true);
    document.addEventListener("beforetoggle", onBeforeToggle, true);
    darkQuery?.addEventListener?.("change", this.#onScheme);
    this.#syncTheme(); // the OS setting may have changed while disconnected
    if (this.#started) return; // moved in the DOM: keep the chrome and data
    this.#started = true;
    if (!this.#root) this.#render();
    highlightAll(this); // a server-rendered page's <code data-k-highlight>
    fitTabs(); // its .k-tabs rows, and those drawn later
    if (this.hasAttribute("bare")) {
      // A bare page (the login page) is unauthenticated: whoever signs in next
      // must not see the previous user's chrome from this tab's cache.
      clearCache();
      this.#me.resolve(null);
      this.#nav.resolve([]);
      const me = fetchJSON("/_kigumi/me").catch(() => null);
      this.#fillSignIn(me);
      me.then(startDev);
      return;
    }
    // Draw the chrome from the last answers at once; the fresh ones replace
    // it below only when they differ.
    const cached = readCache();
    if (cached) this.#paint(cached.me, cleanNav(cached.nav));
    const meP = fetchJSON("/_kigumi/me");
    const navP = fetchJSON("/_kigumi/nav");
    this.#me.resolve(meP);
    this.#nav.resolve(navP);
    this.#load(meP, navP, cached);
    meP.then(startTelemetry, () => {});
    meP.then(startDev, () => {});
  }

  // On a login page, [data-k-title] takes the title, and a[data-k-logins],
  // hidden until then, links to the chooser when there is a choice to make.
  async #fillSignIn(asked) {
    for (const el of this.querySelectorAll("[data-k-title]")) el.textContent = TITLE;
    const back = this.querySelector("a[data-k-logins]");
    if (!back) return;
    const me = await asked;
    if (!(me?.logins?.length > 1) || !isPath(me.login)) return;
    const next = new URLSearchParams(location.search).get("next");
    back.href = me.login + (isPath(next) ? `?next=${encodeURIComponent(next)}` : "");
    back.hidden = false;
  }

  disconnectedCallback() {
    document.removeEventListener("keydown", this.#onKey);
    document.removeEventListener("click", this.#onClick);
    document.removeEventListener("change", this.#onChange);
    document.removeEventListener("toggle", this.#onToggle, true);
    document.removeEventListener("beforetoggle", onBeforeToggle, true);
    darkQuery?.removeEventListener?.("change", this.#onScheme);
  }

  /** Shows a toast; level is "info", "ok", "warning" or "error" ("danger"
   * too, as the tone). Hidden after 5 s. */
  notify(message, level = "info") {
    if (!this.#root) this.#render();
    if (level === "danger") level = "error";
    const toast = h("div", { class: `toast ${LEVELS.includes(level) ? level : "info"}` }, String(message));
    this.#root.toasts.append(toast);
    setTimeout(() => toast.remove(), 5000);
  }

  // #popup shows a new notification: its text, a link to open it and a
  // close button. It stays while pointed at or focused, so it can be read
  // and opened.
  #popup({ text, tone, href, onopen }) {
    if (!this.#root) this.#render();
    const level = tone === "danger" ? "error" : LEVELS.includes(tone) ? tone : "info";
    let timer = 0;
    const toast = h("div", { class: `toast popup ${level}` },
      h("span", { class: "msg" }, String(text)),
      h("a", { href, onclick: (e) => { toast.remove(); onopen?.(e); } }, "Open"),
      h("button", { type: "button", class: "x", "aria-label": "Close", title: "Close", onclick: () => toast.remove() }, glyph("close")));
    const hide = () => { timer = setTimeout(() => toast.remove(), POPUP_FOR); };
    const hold = () => clearTimeout(timer);
    toast.addEventListener("pointerenter", hold);
    toast.addEventListener("pointerleave", hide);
    toast.addEventListener("focusin", hold);
    toast.addEventListener("focusout", (e) => { if (!toast.contains(e.relatedTarget)) hide(); });
    this.#root.toasts.append(toast);
    hide();
  }

  /** Asks a question in a modal dialog and resolves with whether the user
   * agreed: false for Cancel or Escape. Options: title, message (required),
   * confirm (the agreeing button's label, default "OK"), tone ("danger" for
   * one that destroys or cannot be undone; then Cancel has the focus, so
   * Enter does not agree), checkbox ({label, checked}: one option asked
   * with the question; the answer is then {confirmed, checked}, as the
   * catalog's extension confirm answers). */
  confirm({ title = "", message, confirm = "OK", tone, checkbox } = {}) {
    return new Promise((resolve) => {
      const no = h("button", { type: "button", class: "secondary" }, "Cancel");
      const yes = h("button", { type: "button", class: tone === "danger" ? "danger" : null }, String(confirm));
      const head = title ? h("header", {}, h("h2", { id: "k-confirm-title" }, String(title))) : null;
      const text = h("p", { id: "k-confirm-message" }, String(message ?? ""));
      const box = checkbox ? h("input", { type: "checkbox" }) : null;
      if (box) box.checked = checkbox.checked === true;
      const check = box ? h("label", { class: "k-check" }, box, String(checkbox.label ?? "")) : null;
      const dlg = h("dialog", { class: "k-dialog", role: "alertdialog", "aria-describedby": "k-confirm-message",
        "aria-labelledby": title ? "k-confirm-title" : null }, head, text, check, h("footer", {}, no, yes));
      const answer = (v) => {
        dlg.close();
        dlg.remove();
        resolve(box ? { confirmed: v, checked: box.checked } : v);
      };
      no.addEventListener("click", () => answer(false));
      yes.addEventListener("click", () => answer(true));
      dlg.addEventListener("cancel", (e) => {
        e.preventDefault();
        answer(false);
      });
      document.body.append(dlg);
      dlg.showModal();
      (tone === "danger" ? no : yes).focus();
    });
  }

  // The shadow root styles itself with a <style> tag, so any sheet adopted
  // into it belongs to a library inside a page that found its style root
  // through the slot (CodeMirror does). Those rules cannot reach the slotted
  // page, so every such sheet is adopted into the document as well.
  #attach() {
    const shadow = this.attachShadow({ mode: "open" });
    const own = Object.getOwnPropertyDescriptor(ShadowRoot.prototype, "adoptedStyleSheets");
    if (own?.get && own.set) {
      Object.defineProperty(shadow, "adoptedStyleSheets", {
        configurable: true,
        get: () => own.get.call(shadow),
        set: (sheets) => {
          own.set.call(shadow, sheets);
          const doc = document.adoptedStyleSheets;
          const add = [...sheets].filter((s) => !doc.includes(s));
          if (add.length) document.adoptedStyleSheets = [...doc, ...add];
        },
      });
    }
    return shadow;
  }

  #render() {
    const shadow = this.shadowRoot ?? this.#attach();
    const bare = this.hasAttribute("bare");
    const r = (this.#root = {});
    r.theme = h("button", { class: "ibtn", type: "button", onclick: () => this.#toggleTheme() });
    r.main = h("main", { id: "main", tabindex: "-1" });
    r.toasts = h("div", { class: "toasts", role: "status", "aria-live": "polite" });
    // The title next to the logo names the link, so the image itself is
    // decorative. #syncTheme swaps in the dark logo.
    r.logo = h("img", { class: "logo", src: logoFor(effectiveTheme()), alt: "" });
    const brand = h("a", { class: "brand", href: "/" }, r.logo, h("span", {}, TITLE));
    const skip = h("a", { class: "skip", href: "#main", onclick: (e) => { e.preventDefault(); r.main.focus(); } }, "Skip to content");
    shadow.replaceChildren(h("style", {}, STYLE));

    // header and nav are exposed as parts so kit.css can name them for
    // cross-document view transitions from the document's own tree scope.
    if (bare) {
      r.main.append(h("div", { class: "card" }, h("slot")));
      shadow.append(h("header", { part: "header" }, brand, r.theme), r.main, r.toasts);
    } else {
      r.menu = h("button", { id: "menu-btn", class: "ibtn", type: "button", "aria-controls": "nav", "aria-expanded": "false",
        "aria-label": "Navigation", onclick: () => this.#drawer(!r.frame.classList.contains("open")) }, glyph("menu"));
      r.rail = h("button", { id: "rail-btn", class: "ibtn", type: "button", "aria-controls": "nav",
        onclick: () => this.#setRail(!currentRail) }, glyph("panel"));
      r.user = h("div", { class: "user" });
      r.head = h("div", { class: "hitems" });
      r.nav = h("nav", { id: "nav", part: "nav", "aria-label": "Main" });
      r.ver = h("p", { class: "ver", hidden: true });
      r.nav.addEventListener("click", (e) => { if (e.target.closest("a")) this.#drawer(false); });
      r.banner = h("div", { class: "banner", role: "alert", hidden: true });
      r.snav = h("div", { class: "snav", role: "navigation", "aria-label": "Settings", hidden: true });
      r.main.append(r.banner, r.snav, h("slot"));
      r.frame = h("div", { class: "frame" }, r.nav, h("div", { class: "scrim", onclick: () => this.#drawer(false) }), r.main);
      shadow.append(skip, h("header", { part: "header" }, r.menu, r.rail, brand, r.theme, r.head, r.user), r.frame, r.toasts);
      this.#syncRail();
    }
    this.#syncTheme();
  }

  // Shows me (or no user part when null) and the nav items, redrawing each
  // part only when its data differs from what is on screen.
  #paint(me, items) {
    const meJSON = JSON.stringify(me ?? null);
    this.#sub = subOf(me);
    if (meJSON !== this.#shown.me) {
      this.#shown.me = meJSON;
      this.#renderUser(me);
      this.#renderSettings(me);
      this.#renderHeader(me);
      this.#renderVersion(me);
    }
    const navJSON = JSON.stringify(items);
    if (navJSON !== this.#shown.nav) {
      this.#shown.nav = navJSON;
      this.#renderNav(items, me);
    } else if (meJSON !== this.#shown.badgesFor) {
      this.#markNav(items, me); // another user's menu
      navBadges.show(this.#root.nav, this.#sub); // another user's badges
    }
    this.#shown.badgesFor = meJSON;
  }

  // Follows what the person chose elsewhere: their theme, and their zone,
  // which pages made their formatters with, so they start again.
  #takePreferences(info) {
    const prefs = info?.preferences;
    const sub = subOf(info);
    this.#prefsKept = Boolean(sub && prefs && typeof prefs === "object");
    if (!this.#prefsKept) return;
    const theme = prefs.theme === "light" || prefs.theme === "dark" ? prefs.theme : "system";
    if (theme === currentTheme) markThemeSaved(sub);
    else if (theme === "system" && !themeSaved(sub)) this.#saveTheme(); // carries this browser's older choice over
    else {
      setTheme(theme);
      markThemeSaved(sub);
      this.#syncTheme();
    }
    if (rememberZone(prefs.timezone ?? "")) location.reload();
  }

  // Applies the fresh answers. The banner shows only when there is no usable
  // data: a fresh answer failed and the cache has nothing valid to stand in.
  async #load(meP, navP, cached) {
    const [me, nav] = await Promise.allSettled([meP, navP]);
    const info = me.status === "fulfilled" && me.value && typeof me.value === "object" ? me.value : null;
    const login = isPath(info?.login) ? info.login : null;
    const navDenied = nav.status === "rejected" && nav.reason?.status === 401;
    const meDenied = me.status === "rejected" && me.reason?.status === 401;
    // The cache is stale when the user changed, signed out, or the session ended.
    if (cached && (navDenied || meDenied || (info && (subOf(info) === null || subOf(info) !== subOf(cached.me))))) {
      clearCache();
      cached = null;
    }
    if (navDenied && login) {
      location.assign(signInURL(login)); // anonymous and the platform needs a login
      return;
    }
    const meData = info ?? cached?.me ?? null;
    const items = nav.status === "fulfilled" ? await this.#items : cached ? cleanNav(cached.nav) : [];
    this.#paint(meData, items);
    if (info && nav.status === "fulfilled" && subOf(info) !== null) writeCache(info, cleanNav(nav.value));
    else if (info && subOf(info) === null) clearCache();
    const usable = meData && (nav.status === "fulfilled" || cached);
    this.#root.banner.textContent = usable ? "" : UNAVAILABLE;
    this.#root.banner.hidden = Boolean(usable);
    this.#speculate(meData);
    // The zone the person chose may have changed elsewhere: pages made
    // their formatters with the old one, so they start again.
    this.#takePreferences(info);
  }

  // Hover prefetch for same-site page links (Speculation Rules, "moderate":
  // on hover or pointer down). Core's own routes, APIs, the auth providers'
  // mounts and the login page are never prefetched. Browsers without support
  // skip it, and so does a page that does not know me (it cannot tell where
  // the auth mounts are).
  #speculate(me) {
    if (speculated) return;
    if (!me) return;
    if (!HTMLScriptElement.supports?.("speculationrules")) return;
    speculated = true;
    const skip = ["/_kigumi", "/_kigumi/*", "/api", "/api/*"];
    // Every auth provider's mount (from its login page and the logout path),
    // and the login page itself, which may be the ui.v1 chooser under a mount
    // that must stay prefetchable (/home/login).
    const logins = Array.isArray(me?.logins) ? me.logins.map((l) => l?.href) : [];
    for (const seg of new Set([...logins, me?.logout].map(firstSegment))) {
      if (seg) skip.push(`/${seg}`, `/${seg}/*`);
    }
    if (isPath(me?.login)) skip.push(me.login.split(/[?#]/)[0]);
    const rules = {
      prefetch: [{
        source: "document",
        where: { and: [{ href_matches: "/*" }, ...skip.map((p) => ({ not: { href_matches: p } }))] },
        eagerness: "moderate",
      }],
    };
    const script = h("script", { type: "speculationrules" });
    script.textContent = JSON.stringify(rules);
    document.head.append(script);
  }

  #renderNav(items, me) {
    this.#root.nav.replaceChildren(...items.map((item) =>
      h("a", { href: item.path, "data-badge": badgeRef(item.badge) },
        navIcon(item), h("span", { class: "label" }, String(item.label ?? item.path)))), this.#root.ver);
    this.#markNav(items, me);
    navBadges.show(this.#root.nav, this.#sub);
    this.#syncRail();
  }

  // Marks the sidebar item the page belongs to. A Settings section belongs to
  // none, even one whose path it is below, such as the shell's own Home.
  #markNav(items, me) {
    const current = this.#root.main.classList.contains("settings") ? null : currentItem(items, location.pathname, me);
    this.#root.nav.querySelectorAll("a").forEach((a, i) => {
      if (current && items[i] === current) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    });
  }

  // Shows core's version at the foot of the sidebar when /_kigumi/me tells
  // it: to signed-in users who are not guests, unless server.hideVersion.
  #renderVersion(me) {
    const ver = this.#root.ver;
    if (!ver) return;
    const v = typeof me?.version === "string" ? me.version : "";
    ver.textContent = v ? "kigumi " + v : "";
    ver.title = ver.textContent;
    ver.hidden = !v;
  }

  // Collapses the sidebar to a rail of icons, or expands it, and remembers it.
  #setRail(rail) {
    currentRail = rail;
    applyRail(rail);
    saveRail(rail);
    this.#syncRail();
  }

  // Matches the chrome to currentRail: the frame class, the button's label and
  // the nav links' tooltips, which only the rail needs.
  #syncRail() {
    const { frame, rail: btn, nav } = this.#root ?? {};
    if (!frame) return;
    frame.classList.toggle("rail", currentRail);
    const label = currentRail ? "Expand sidebar" : "Collapse sidebar";
    btn.setAttribute("aria-label", label);
    btn.setAttribute("aria-expanded", String(!currentRail));
    btn.title = label;
    for (const a of nav.querySelectorAll("a")) {
      if (currentRail) a.title = [a.querySelector(".label")?.textContent, a.querySelector(".k-badge")?.title].filter(Boolean).join(": ");
      else a.removeAttribute("title");
    }
  }

  // On a page that is a section of the person's Settings, draws the
  // sections beside it, the current one marked.
  #renderSettings(me) {
    const { main, snav } = this.#root;
    if (!snav) return;
    const items = settingsItems(me);
    // An administrator's page (admin attribute) is never one, wherever it is.
    const current = this.hasAttribute("admin") ? null : settingsSection(me, location.pathname);
    // A page's own link to Settings, such as on the person's profile.
    for (const a of document.querySelectorAll("a[data-k-settings]")) {
      if (items.length) a.href = items[0].href;
      else a.removeAttribute("href");
      a.hidden = !items.length;
    }
    const on = current !== null;
    main.classList.toggle("settings", on);
    snav.hidden = !on;
    snav.replaceChildren(...(on ? [h("p", { class: "stitle" }, "Settings"), ...items.map((i) =>
      h("a", { href: i.href, "aria-current": i.href === current?.href ? "page" : null }, rowIcon(i.icon), h("span", {}, i.label)))] : []));
  }

  #renderUser(me) {
    const box = this.#root.user;
    this.#root.userBtn = this.#root.userPop = this.#root.reset = null;
    box.replaceChildren();
    if (!me) return;
    const login = isPath(me.login) ? me.login : null;
    const u = me.user && typeof me.user === "object" ? me.user : null;
    if (!u || u.guest) {
      if (u) this.#menuOf("Guest", me, h("span", { class: "guest" }, "Guest"));
      if (login) box.append(h("a", { class: "signin", href: signInURL(login) }, "Sign in"));
      return;
    }
    // Without a display name, the user name: alice for user:default/alice.
    const sub = String(u.sub ?? "");
    const name = String(u.name || sub.split("/").pop());
    const groups = Array.isArray(u.groups) ? u.groups : [];
    const icon = rowIcon;
    this.#menuOf(name, me, [avatar(name, u.picture), h("span", { class: "name" }, name)], (links, group, reset) => [
      h("div", { class: "who" },
        h("strong", {}, name),
        u.email ? h("span", { class: "muted" }, String(u.email)) : null,
        sub && sub !== name ? h("span", { class: "muted" }, sub) : null,
        groups.length ? h("div", { class: "chips", "aria-label": "Groups" }, ...groups.map((g) => h("span", { class: "chip" }, String(g)))) : null),
      // With a Settings page, the person's own pages are its sections;
      // an older core lists them here.
      h("div", { class: "acts" },
        isPath(me.profile) ? h("a", { href: me.profile, class: "ic" }, icon("user"), "Your profile") : null,
        isPath(me.settings)
          ? h("a", { href: me.settings, class: "ic" }, icon("settings"), "Settings")
          : isPath(me.sessions) ? h("a", { href: me.sessions, class: "ic" }, icon("shield"), "Signed-in devices") : null,
        ...links("account")),
      group("Administration", "admin"),
      group("Help", "help"),
      h("div", { class: "acts" },
        reset,
        isPath(me.logout)
          ? h("form", { method: "post", action: me.logout, onsubmit: clearCache }, h("button", { type: "submit", class: "ic" }, icon("logout"), "Sign out"))
          : null)]);
  }

  // The user menu under a button with face. A guest's has only help.
  #menuOf(name, me, face, parts = (links, group, reset) => [group("Help", "help"), h("div", { class: "acts" }, reset)]) {
    const reset = h("button", { type: "button", class: "ic", onclick: () => { this.theme = "system"; } }, rowIcon("monitor"), "Match system theme");
    // Plugins' links (/_kigumi/me menu), already filtered for this user.
    const menu = Array.isArray(me.menu) ? me.menu.filter((m) => m && isPath(m.href) && typeof m.label === "string") : [];
    const links = (section) => menu.filter((m) => m.section === section && !(section === "account" && isPath(me.settings))).map((m) =>
      h("a", { href: m.href, class: "ic" }, rowIcon(ICON_NAMES.has(m.icon) ? m.icon : ""), m.label));
    const group = (title, section) => {
      const items = links(section);
      if (section === "help" && GUIDE) {
        const away = !isPath(GUIDE);
        items.unshift(h("a", { href: GUIDE, class: "ic", target: away ? "_blank" : null, rel: away ? "noopener noreferrer" : null, title: away ? "Opens in a new tab" : null }, rowIcon("book"), "User guide"));
      }
      return items.length ? h("div", { class: "acts", role: "group", "aria-label": title }, h("div", { class: "sect", "aria-hidden": "true" }, title), ...items) : null;
    };
    const pop = h("div", { class: "pop", id: "user-menu", hidden: true }, ...parts(links, group, reset));
    if (!pop.querySelector("a, form")) { // a guest, and no help to give
      this.#root.user.append(...[face].flat());
      return;
    }
    const btn = h("button", { class: "ubtn", type: "button", "aria-expanded": "false", "aria-controls": "user-menu", "aria-label": name,
      onclick: () => this.#userMenu(pop.hidden) }, ...[face].flat(), glyph("chevron"));
    Object.assign(this.#root, { userBtn: btn, userPop: pop, reset });
    this.#root.user.append(btn, pop);
    this.#syncTheme();
  }

  // Plugins' top bar items (/_kigumi/me header), for signed-in people, in
  // the order the header config names them. One whose panel is inbox.v1 is
  // the bell; the rest, and panels this shell does not know, are links.
  #renderHeader(me) {
    const box = this.#root.head;
    this.#bell?.stop();
    this.#bell = null;
    box.replaceChildren();
    const u = me?.user && typeof me.user === "object" ? me.user : null;
    if (!u || u.guest) return;
    liveEvents.start();
    let items = Array.isArray(me.header) ? me.header.filter((i) => i && isPath(i.href) && typeof i.label === "string") : [];
    if (HEADER) items = HEADER.map((ref) => items.find((i) => `${i.plugin}/${i.id}` === ref)).filter(Boolean);
    for (const item of items) {
      const link = h("a", { class: "ibtn", href: item.href, title: item.label }, navIcon(item));
      labelled(link, item);
      if (item.panel === "inbox.v1" && !this.#bell) {
        this.#bell = new Bell(item, link, { opening: (b) => this.#closeMenus(b), notify: (m, l) => this.notify(m, l), popup: (p) => this.#popup(p) });
        box.append(this.#bell.el);
      } else {
        box.append(link);
      }
    }
    headerBadges.show(box, subOf(me));
  }

  // Closes the chrome's popups but keep, so one is open at a time.
  #closeMenus(keep) {
    if (keep !== "user") this.#userMenu(false);
    if (keep !== this.#bell && this.#bell?.isOpen) this.#bell.open(false);
  }

  #userMenu(open) {
    const { userBtn, userPop } = this.#root;
    if (!userBtn) return;
    if (open) this.#closeMenus("user");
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
    const page = document.querySelector("details.k-menu[open]");
    if (page) {
      page.open = false;
      page.querySelector("summary")?.focus();
    } else if (userPop && !userPop.hidden) {
      this.#userMenu(false);
      userBtn.focus();
    } else if (this.#bell?.isOpen) {
      this.#bell.open(false);
      this.#bell.btn.focus();
    } else if (frame?.classList.contains("open")) {
      this.#drawer(false);
      menu.focus();
    }
  }

  // Closes the user menu or the bell on a click anywhere outside it.
  #outside(e) {
    const { user, userPop } = this.#root ?? {};
    const path = e.composedPath();
    if (userPop && !userPop.hidden && !path.includes(user)) this.#userMenu(false);
    if (this.#bell?.isOpen && !path.includes(this.#bell.el)) this.#bell.open(false);
  }

  // Page helpers from kit.css: an open .k-menu closes on a click outside it or
  // on one of its items; a [data-k-copy="id"] button copies that element's text,
  // a [data-k-copy-text] button its own attribute's (an entity page's
  // sandboxed extension, whose copy has no ids and whose frame may not be
  // let at the clipboard).
  #pageClick(e) {
    const t = e.target instanceof Element ? e.target : null;
    for (const m of document.querySelectorAll("details.k-menu[open]")) {
      if (t && m.contains(t) && !t.closest(".k-menu > div > :is(a, button)")) continue;
      // Its button has the focus next, not nothing.
      if (m.contains(document.activeElement)) m.querySelector("summary")?.focus({ preventScroll: true });
      m.open = false;
    }
    // Opened here, not by the browser: its toggle event comes after the menu
    // is drawn, and placing it then would show it jump.
    const m = t?.closest("details.k-menu > summary, a, button, input, label")?.parentElement;
    this.#giveBackRoom();
    if (m?.matches("details.k-menu") && !e.defaultPrevented) {
      e.preventDefault();
      m.open = !m.open;
      this.#placeMenu(m);
    }
    const btn = t?.closest("[data-k-copy], [data-k-copy-text]");
    if (!btn) return;
    const text = btn.hasAttribute("data-k-copy-text")
      ? btn.getAttribute("data-k-copy-text")
      : document.getElementById(btn.getAttribute("data-k-copy"))?.textContent;
    this.#copy(text ?? "", btn);
  }

  // Page helper: an open .k-menu stays inside what would cut it off, the
  // window or a box that clips, such as an entity page's extension. It opens
  // upwards when there is no room below, and the box grows when there is none
  // above either.
  #pageToggle(e) {
    const m = e.target;
    if (m instanceof HTMLDetailsElement && m.matches(".k-menu")) this.#placeMenu(m);
  }

  // giveBackRoom ends the room made for a menu that is closed or gone.
  #giveBackRoom() {
    for (const box of document.querySelectorAll("[data-k-menu-room]")) {
      if (box.querySelector("details.k-menu[open]")) continue;
      box.style.minHeight = "";
      box.removeAttribute("data-k-menu-room");
    }
  }

  #placeMenu(m) {
    m.removeAttribute("data-k-up");
    const panel = m.querySelector(":scope > div");
    let box = m.parentElement;
    while (box) {
      const c = getComputedStyle(box);
      if (/paint|strict|content/.test(c.contain) || c.overflowY !== "visible") break;
      box = box.parentElement;
    }
    if (box === document.body || box === document.documentElement) box = null;
    this.#giveBackRoom();
    if (!m.open || !panel) return;
    const at = m.getBoundingClientRect();
    const need = panel.getBoundingClientRect().height + 8;
    const clip = box?.getBoundingClientRect();
    const top = Math.max(clip?.top ?? 0, this.shadowRoot?.querySelector("header")?.getBoundingClientRect().bottom ?? 0);
    if (at.bottom + need <= Math.min(clip?.bottom ?? Infinity, innerHeight)) return;
    if (at.top - need >= top) m.setAttribute("data-k-up", "");
    else if (clip && at.bottom + need > clip.bottom) {
      box.style.minHeight = `${Math.ceil(at.bottom + need - clip.top)}px`;
      box.setAttribute("data-k-menu-room", "");
    }
  }

  // Page helper: a <form data-k-autosubmit> submits itself when one of its
  // <select>s changes, so filter forms need no Apply click. The form keeps
  // its submit button for when this script is not running.
  #pageChange(e) {
    const form = e.target instanceof HTMLSelectElement ? e.target.form : null;
    if (form?.hasAttribute("data-k-autosubmit")) form.requestSubmit();
  }

  async #copy(text, btn) {
    try {
      // navigator.clipboard exists only on secure origins (https, localhost).
      await navigator.clipboard.writeText(text);
      this.notify("Copied to clipboard", "ok");
      if (btn) copied(btn);
    } catch {
      this.notify("Copy isn't available here. Select the text instead.", "error");
    }
  }

  // Two states: switch to the opposite of the theme in effect.
  #toggleTheme() {
    this.theme = effectiveTheme() === "dark" ? "light" : "dark";
  }

  // The toggle shows the theme in effect (sun or moon); the user menu offers
  // "Match system theme" only while an explicit choice is stored.
  #syncTheme() {
    const { theme: btn, reset, logo } = this.#root ?? {};
    if (!btn) return;
    const shown = effectiveTheme();
    if (logo && logo.getAttribute("src") !== logoFor(shown)) logo.setAttribute("src", logoFor(shown));
    const label = shown === "dark" ? "Switch to light theme" : "Switch to dark theme";
    btn.setAttribute("aria-label", label);
    btn.title = label;
    btn.replaceChildren(glyph(shown));
    if (reset) reset.hidden = currentTheme === "system";
  }
}

if (!customElements.get("kigumi-shell")) customElements.define("kigumi-shell", KigumiShell);
