// What every isolation mode needs on the page: the theme, the context's
// fetch, navigation and the part of an extension in view.

import { apiURL, sitePath } from "./paths.js";

export const MOUNT_TIMEOUT = 20000;
const MAX_BODY = 10 << 20;
const METHODS = new Set(["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"]);
const HEADERS = ["accept", "content-type"];

const darkQuery = matchMedia("(prefers-color-scheme: dark)");

// theme follows the shell: an explicit data-theme on <html>, else the system.
export function theme() {
  const t = document.documentElement.dataset.theme;
  if (t === "dark" || t === "light") return t;
  return darkQuery.matches ? "dark" : "light";
}

const themeListeners = new Set();
let lastTheme = theme();
function themeChanged() {
  const t = theme();
  if (t === lastTheme) return;
  lastTheme = t;
  for (const f of themeListeners) f(t);
}
new MutationObserver(themeChanged).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
darkQuery.addEventListener("change", themeChanged);

// onTheme calls f with the theme whenever it changes, until the function
// it returns is called.
export function onTheme(f) {
  themeListeners.add(f);
  return () => themeListeners.delete(f);
}

// request performs one context fetch for an extension: req is
// {path, method, headers, body}. The answer is plain data so it can cross
// into a frame: {status, statusText, headers, body}.
export async function request(apiBase, req) {
  const method = String(req.method ?? "GET").toUpperCase();
  if (!METHODS.has(method)) throw new TypeError(`method ${method} is not allowed`);
  const headers = {};
  for (const [k, v] of Object.entries(req.headers ?? {})) {
    if (HEADERS.includes(k.toLowerCase())) headers[k] = String(v);
  }
  const body = req.body == null || method === "GET" || method === "HEAD" ? undefined : String(req.body);
  const r = await fetch(apiURL(apiBase, req.path), { method, headers, body, credentials: "same-origin", redirect: "error" });
  const text = await r.text();
  if (text.length > MAX_BODY) throw new Error("response too large");
  const ct = r.headers.get("content-type");
  return { status: r.status, statusText: r.statusText, headers: ct ? { "content-type": ct } : {}, body: text };
}

// toRequest turns fetch(path, init) arguments into a request.
export function toRequest(path, init = {}) {
  const headers = {};
  new Headers(init.headers ?? {}).forEach((v, k) => (headers[k] = v));
  return { path, method: init.method ?? "GET", headers, body: init.body ?? null };
}

// toResponse builds a Response from a request's answer.
export function toResponse(a) {
  const noBody = [101, 204, 205, 304].includes(a.status);
  return new Response(noBody ? null : a.body, { status: a.status, statusText: a.statusText, headers: a.headers });
}

export function navigate(path) {
  if (!sitePath(path)) throw new TypeError("navigate takes a path on this site");
  location.assign(path);
}

// coveredTop is how much of the top of the window a sticky bar covers, as
// the page declares it with scroll-padding-top.
export function coveredTop() {
  return parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop) || 0;
}

// visiblePart is the part of box in view, in box coordinates: {top, height}.
export function visiblePart(box) {
  const r = box.getBoundingClientRect();
  const top = Math.min(Math.max(0, coveredTop() - r.top), r.height);
  const bottom = Math.min(r.height, innerHeight - r.top);
  return { top: Math.round(top), height: Math.max(0, Math.round(bottom - top)) };
}

// scrollToOffset scrolls the page so that offset top of box is at the top
// of the area in view. The box's own scroll offset is how far its top is
// above that area, so asking for the offset it is at (0 while its top is
// in view) leaves the page where it is.
export function scrollToOffset(box, top, smooth) {
  if (!Number.isFinite(top)) return;
  const r = box.getBoundingClientRect();
  const to = Math.min(Math.max(0, top), r.height);
  if (Math.abs(to - Math.max(0, coveredTop() - r.top)) < 1) return;
  const y = scrollY + r.top + to - coveredTop();
  scrollTo({ top: y, behavior: smooth ? "smooth" : "instant" });
}

// watchViewport calls f with box's visible part whenever it changes, until
// the function it returns is called.
const viewportWatchers = new Set(); // {box, f, last}
let viewportQueued = false;
function checkViewports() {
  if (viewportQueued) return;
  viewportQueued = true;
  requestAnimationFrame(() => {
    viewportQueued = false;
    for (const w of viewportWatchers) {
      const v = visiblePart(w.box);
      if (v.top === w.last?.top && v.height === w.last?.height) continue;
      w.last = v;
      w.f(v);
    }
  });
}
addEventListener("scroll", checkViewports, { passive: true });
addEventListener("resize", checkViewports);
const boxObserver = new ResizeObserver(checkViewports);
export function watchViewport(box, f) {
  const w = { box, f, last: visiblePart(box) };
  viewportWatchers.add(w);
  boxObserver.observe(box);
  return () => {
    viewportWatchers.delete(w);
    if (![...viewportWatchers].some((o) => o.box === box)) boxObserver.unobserve(box);
  };
}

// setViewportVars mirrors a viewport into CSS custom properties on el.
export function setViewportVars(el, v) {
  el.style.setProperty("--kigumi-viewport-top", `${v.top}px`);
  el.style.setProperty("--kigumi-viewport-height", `${v.height}px`);
}

export function withTimeout(promise, what) {
  let timer;
  return Promise.race([
    promise,
    new Promise((_, reject) => (timer = setTimeout(() => reject(new Error(`${what} timed out`)), MOUNT_TIMEOUT))),
  ]).finally(() => clearTimeout(timer));
}
