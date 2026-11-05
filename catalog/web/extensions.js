// Mounts the entity extensions on the page: tabs and cards that other plugins
// add (catalog-entity-ui.v1). Each extension gets a kigumi context (entity,
// fetch to its plugin's API, navigate, theme, viewport) and runs either in the page
// ("native", for plugins the operator trusts) or in a sandboxed frame
// ("frame") whose only way out is that context, bridged over a
// MessageChannel. Each extension is mounted on its own, so one that fails
// leaves a note in its place only.

const MOUNT_TIMEOUT = 20000;
const MAX_BODY = 10 << 20;
const MAX_HEIGHT = 100000;
const METHODS = new Set(["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"]);
const HEADERS = ["accept", "content-type"];
const SANDBOX = "allow-scripts allow-popups allow-popups-to-escape-sandbox allow-downloads";
const SCROLL_KEYS = new Set(["ArrowDown", "ArrowUp", "PageDown", "PageUp", " ", "Home", "End"]);

const darkQuery = matchMedia("(prefers-color-scheme: dark)");

// theme follows the shell: an explicit data-theme on <html>, else the system.
function theme() {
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

// sitePath accepts a path on this site: absolute, not protocol-relative.
function sitePath(p) {
  return typeof p === "string" && p.startsWith("/") && !p.startsWith("//") && !p.startsWith("/\\");
}

// apiURL is apiBase + path, refusing anything that could leave the
// plugin's API: dot segments, empty segments, backslashes and their
// percent-encoded forms.
function apiURL(apiBase, path) {
  if (typeof path !== "string" || !path.startsWith("/")) throw new TypeError("path must start with /");
  const p = path.split(/[?#]/, 1)[0];
  if (/(^|\/)\.\.?(\/|$)|\/\/|\\|%2e|%2f|%5c/i.test(p)) throw new TypeError("path must stay under the plugin's API");
  return apiBase + path;
}

// request performs one context fetch for an extension: req is
// {path, method, headers, body}. The answer is plain data so it can cross
// into a frame: {status, statusText, headers, body}.
async function request(apiBase, req) {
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
function toRequest(path, init = {}) {
  const headers = {};
  new Headers(init.headers ?? {}).forEach((v, k) => (headers[k] = v));
  return { path, method: init.method ?? "GET", headers, body: init.body ?? null };
}

// toResponse builds a Response from a request's answer.
function toResponse(a) {
  const noBody = [101, 204, 205, 304].includes(a.status);
  return new Response(noBody ? null : a.body, { status: a.status, statusText: a.statusText, headers: a.headers });
}

// entityPath is the page of the entity ref, or of one of its extension tabs
// ("<plugin>/<id>"). frame.js has the same function.
function entityPath(catalogPath, ref, extension) {
  const m = /^([^:/]+):([^:/]+)\/([^:/]+)$/.exec(String(ref));
  if (!m) throw new TypeError("not an entity ref");
  const [kind, ns, name] = m.slice(1).map(encodeURIComponent);
  let p = `${catalogPath}/${kind.toLowerCase()}/${ns}/${name}`;
  if (extension != null) {
    const x = /^([a-z0-9-]+)\/([a-z0-9-]+)$/.exec(String(extension));
    if (!x) throw new TypeError("extension must be <plugin>/<id>");
    p += `/-/${x[1]}/${x[2]}`;
  }
  return p;
}

// coveredTop is how much of the top of the window a sticky bar covers, as
// the page declares it with scroll-padding-top.
function coveredTop() {
  return parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop) || 0;
}

// visiblePart is the part of box in view, in box coordinates: {top, height}.
function visiblePart(box) {
  const r = box.getBoundingClientRect();
  const top = Math.min(Math.max(0, coveredTop() - r.top), r.height);
  const bottom = Math.min(r.height, innerHeight - r.top);
  return { top: Math.round(top), height: Math.max(0, Math.round(bottom - top)) };
}

// watchViewport calls f with box's visible part whenever it changes.
const viewportWatchers = new Map();
let viewportQueued = false;
function checkViewports() {
  if (viewportQueued) return;
  viewportQueued = true;
  requestAnimationFrame(() => {
    viewportQueued = false;
    for (const [box, w] of viewportWatchers) {
      // A frame over the window keeps its content, and so its viewport.
      if (box.classList.contains("ext-frame-over")) continue;
      const v = visiblePart(box);
      if (v.top === w.last?.top && v.height === w.last?.height) continue;
      w.last = v;
      w.f(v);
    }
  });
}
addEventListener("scroll", checkViewports, { passive: true });

// pageScrolls holds the page's latest scrolls: when each was (as
// performance.timeOrigin + now, the same in every frame) and where from.
const pageScrolls = [];
let pageAt = [scrollX, scrollY];
addEventListener(
  "scroll",
  () => {
    pageScrolls.push({ at: performance.timeOrigin + performance.now(), from: pageAt });
    if (pageScrolls.length > 20) pageScrolls.shift();
    pageAt = [scrollX, scrollY];
  },
  { passive: true },
);
addEventListener("resize", checkViewports);
const boxObserver = new ResizeObserver(checkViewports);
function watchViewport(box, f) {
  viewportWatchers.set(box, { f, last: visiblePart(box) });
  boxObserver.observe(box);
}

// setViewportVars mirrors a viewport into CSS custom properties on el.
function setViewportVars(el, v) {
  el.style.setProperty("--kigumi-viewport-top", `${v.top}px`);
  el.style.setProperty("--kigumi-viewport-height", `${v.height}px`);
}

function navigate(path) {
  if (!sitePath(path)) throw new TypeError("navigate takes a path on this site");
  location.assign(path);
}

function failed(slot, err) {
  console.error(`entity extension ${slot.dataset.plugin}/${slot.dataset.element}:`, err);
  const note = document.createElement("p");
  note.className = "ext-failed";
  note.textContent = "This extension could not be loaded.";
  slot.replaceChildren(note);
}

function withTimeout(promise, what) {
  let timer;
  return Promise.race([
    promise,
    new Promise((_, reject) => (timer = setTimeout(() => reject(new Error(`${what} timed out`)), MOUNT_TIMEOUT))),
  ]).finally(() => clearTimeout(timer));
}

async function mountNative(slot, d, data) {
  await withTimeout(import(d.module), "loading the module");
  await withTimeout(customElements.whenDefined(d.element), "defining the element");
  const el = document.createElement(d.element);
  const ctx = {
    ...data,
    theme: theme(),
    isolation: "native",
    fetch: async (path, init) => toResponse(await request(d.api, toRequest(path, init))),
    navigate,
    entityPath: (ref, extension) => entityPath(data.catalogPath, ref, extension),
  };
  themeListeners.add((t) => {
    ctx.theme = t;
    el.dispatchEvent(new CustomEvent("kigumi:theme", { detail: { theme: t } }));
  });
  el.kigumi = ctx;
  slot.replaceChildren(el);
  ctx.viewport = visiblePart(el);
  setViewportVars(el, ctx.viewport);
  watchViewport(el, (v) => {
    ctx.viewport = v;
    setViewportVars(el, v);
    el.dispatchEvent(new CustomEvent("kigumi:viewport", { detail: { viewport: v } }));
  });
}

// isEditable reports whether keys typed at el are text, not scrolling.
function isEditable(el) {
  return !!el?.closest?.("input, textarea, select, [contenteditable]:not([contenteditable=false])");
}

// keyDelta is how far a scroll key moves a window of the given height, or
// null for one that moves to an end.
function keyDelta(key, shift, height) {
  switch (key) {
    case "ArrowDown":
      return 40;
    case "ArrowUp":
      return -40;
    case "PageDown":
      return height * 0.875;
    case "PageUp":
      return -height * 0.875;
    case " ":
      return (shift ? -1 : 1) * height * 0.875;
  }
  return null;
}

// fillPage lays out a framed tab: it fills the window below the top bar and
// ends the page. The page scrolls until the frame reaches the bar; then it
// is at its end and the frame, told so, scrolls its own document; scrolling
// up past the frame's top goes back to the page, as the browser chains
// scrolls. Inside, the frame is an ordinary window the size of the area in
// view, so sticky and fixed parts, vh and scroll events work as on a page.
function fillPage(frame, send) {
  document.documentElement.classList.add("k-ext-fill");
  let atEnd = null;
  // The frame is the window's height below the bar and reaches over what
  // follows it (padding) to the page's end, measured with the frame that
  // tall so that a page's minimum height does not count.
  const size = () => {
    frame.style.height = `${Math.max(200, innerHeight - coveredTop())}px`;
    frame.style.marginBottom = "0px";
    const below = document.documentElement.scrollHeight - (frame.getBoundingClientRect().bottom + scrollY);
    frame.style.marginBottom = `${-Math.max(0, below)}px`;
  };
  const check = () => {
    const end = scrollY >= document.documentElement.scrollHeight - innerHeight - 1;
    if (end === atEnd) return;
    atEnd = end;
    send({ type: "page", atEnd: end });
  };
  size();
  check();
  addEventListener("resize", () => {
    size();
    check();
  });
  addEventListener("scroll", check, { passive: true });
  // With the frame at the bar, scrolling anywhere on the page scrolls the
  // frame, as one document would: down always, up until the frame is at its
  // top, after which the page comes back. Parts of the page that scroll
  // themselves (the shell's menu) keep their scrolling.
  let frameScrolled = false;
  const toFrame = (up) => atEnd && (!up || frameScrolled);
  addEventListener(
    "wheel",
    (e) => {
      if (e.defaultPrevented || e.ctrlKey || e.deltaY === 0 || Math.abs(e.deltaX) > Math.abs(e.deltaY)) return;
      const dy = e.deltaY * (e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? innerHeight : 1);
      if (!toFrame(dy < 0) || scrollsItself(e.composedPath()[0], dy)) return;
      e.preventDefault();
      send({ type: "wheel", dy });
    },
    { passive: false },
  );
  addEventListener("keydown", (e) => {
    if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || !SCROLL_KEYS.has(e.key)) return;
    const dy = keyDelta(e.key, e.shiftKey, innerHeight);
    const up = dy != null ? dy < 0 : e.key === "Home";
    if (!toFrame(up) || isEditable(e.target)) return;
    e.preventDefault();
    send({ type: "key", key: e.key, shift: e.shiftKey });
  });
  return {
    pin: () => scrollTo({ top: document.documentElement.scrollHeight, behavior: "instant" }),
    scrolled: (v) => (frameScrolled = !!v),
  };
}

// scrollsItself reports whether el is in a box of the page that can still
// scroll by dy itself.
function scrollsItself(el, dy) {
  for (let n = el; n && n !== document.body && n !== document.documentElement; n = n.parentElement ?? n.getRootNode?.().host) {
    if (!(n instanceof Element)) continue;
    const o = getComputedStyle(n).overflowY;
    if (o !== "auto" && o !== "scroll") continue;
    if (dy > 0 ? n.scrollTop + n.clientHeight < n.scrollHeight - 1 : n.scrollTop > 0) return true;
  }
  return false;
}

// The page and a frame draw in different processes, so a change they make
// together (a frame going over the window, say) is agreed for a time a
// little ahead, and each side makes its part on its first animation frame
// at or after it: both land in the same frame on screen.
const SWITCH_AHEAD = 50;
function switchAt(time, f) {
  const step = (ts) => (performance.timeOrigin + ts >= time ? f() : requestAnimationFrame(step));
  requestAnimationFrame(step);
}

// overWindow lays frame over the whole window while a dialog is open in it,
// so that the dialog, fixed to the frame's window, is where it would be on
// a page and its backdrop covers the page. The frame keeps its content
// where it was (frame.js), and a spacer keeps the frame's place in the page.
// It returns a function that puts the frame back.
function overWindow(frame, send, since) {
  // Opening a dialog focuses it, and the browser may scroll the page to show
  // it in the frame's box, as it is until the frame is over the window. A
  // page does not move for its dialogs: put it back, and hold it there.
  // A scroll is told on the next frame, so the latest may not be logged yet.
  const [left, top] = pageScrolls.find((s) => s.at >= since)?.from ?? pageAt;
  if (scrollX !== left || scrollY !== top) scrollTo({ left, top, behavior: "instant" });
  const [x, y] = [scrollX, scrollY];
  const hold = () => (scrollX !== x || scrollY !== y) && scrollTo({ left: x, top: y, behavior: "instant" });
  addEventListener("scroll", hold);
  const r = frame.getBoundingClientRect();
  const box = {
    left: r.left,
    top: r.top,
    width: r.width,
    below: innerHeight - r.bottom,
    // The part of it in view, not under the top bar or past the window.
    shownTop: Math.max(r.top, coveredTop()),
    shownBottom: Math.min(r.bottom, innerHeight),
  };
  const spacer = document.createElement("div");
  spacer.style.height = `${r.height}px`;
  spacer.style.marginBottom = frame.style.marginBottom;
  let back = false;
  const at = performance.timeOrigin + performance.now() + SWITCH_AHEAD;
  send({ type: "over", box, at });
  switchAt(at, () => {
    if (back) return;
    frame.before(spacer);
    frame.classList.add("ext-frame-over");
  });
  return () => {
    back = true;
    const at = performance.timeOrigin + performance.now() + SWITCH_AHEAD;
    send({ type: "over", box: null, at });
    switchAt(at, () => {
      removeEventListener("scroll", hold);
      frame.classList.remove("ext-frame-over");
      spacer.remove();
      checkViewports();
    });
  };
}

function mountFrame(slot, d, data) {
  return new Promise((resolve, reject) => {
    const frame = document.createElement("iframe");
    frame.className = "ext-frame";
    frame.title = d.title;
    frame.setAttribute("sandbox", SANDBOX);

    // A tab owns the page: it fills it and shares its fragment. Cards, as
    // many as there are, grow to their content in the page's flow.
    const fill = d.placement === "tab";
    if (fill) frame.classList.add("ext-frame-fill");
    // frame.html loads kit.css and frame.js, which asks the page for its
    // extension once it listens. A tab's frame starts at the page's fragment.
    frame.src = new URL("frame.html", import.meta.url).href + (fill ? location.hash : "");
    let port;
    let page;
    let restore = null;
    const timer = setTimeout(() => fail(new Error("the frame did not start")), MOUNT_TIMEOUT);
    const fail = (err) => {
      clearTimeout(timer);
      removeEventListener("message", onReady);
      port?.close();
      reject(err);
    };
    // The frame has an opaque origin, so it is known by its window only.
    const onReady = (e) => {
      if (e.source !== frame.contentWindow || e.data?.type !== "kigumi:ready") return;
      removeEventListener("message", onReady);
      const ch = new MessageChannel();
      port = ch.port1;
      port.onmessage = (m) => onFrameMessage(m.data);
      const hash = fill ? location.hash : "";
      const layout = fill ? "fill" : "grow";
      const context = { ...data, theme: theme(), isolation: "frame", viewport: visiblePart(frame) };
      frame.contentWindow.postMessage(
        { type: "kigumi:init", module: d.module, element: d.element, layout, hash, context },
        "*",
        [ch.port2],
      );
      themeListeners.add((t) => port.postMessage({ type: "theme", theme: t }));
      watchViewport(frame, (v) => port.postMessage({ type: "viewport", viewport: v }));
      if (fill) {
        page = fillPage(frame, (m) => port.postMessage(m));
        // The page's fragment changed (a link, the address bar): the frame
        // follows.
        addEventListener("hashchange", () => port.postMessage({ type: "hash", hash: location.hash }));
      }
    };
    const onFrameMessage = (m) => {
      switch (m?.type) {
        case "mounted":
          clearTimeout(timer);
          resolve();
          break;
        case "error":
          fail(new Error(String(m.message)));
          break;
        case "resize": {
          if (fill) break;
          const h = Math.min(Math.max(0, Math.ceil(Number(m.height) || 0)), MAX_HEIGHT);
          frame.style.height = `${h}px`;
          break;
        }
        case "scrolled":
          page?.scrolled(m.scrolled);
          break;
        case "modal":
          if (!m.open === !restore) break;
          if (m.open) restore = overWindow(frame, (x) => port.postMessage(x), Number(m.at));
          else {
            restore();
            restore = null;
          }
          break;
        case "pin":
          // The frame scrolled itself (to a fragment, say): bring it fully
          // into view.
          page?.pin();
          break;
        case "keyscroll": {
          // A scroll key the frame cannot use, for the page.
          const dy = Number(m.dy);
          if (Number.isFinite(dy)) scrollBy({ top: Math.max(-innerHeight * 2, Math.min(dy, innerHeight * 2)), behavior: "instant" });
          break;
        }
        case "scroll": {
          // Bring frame offset top to the top of the visible part; the
          // frame can only scroll the page within its own box.
          const y = Number(m.top);
          if (fill || !Number.isFinite(y)) break;
          const r = frame.getBoundingClientRect();
          const top = scrollY + r.top + Math.min(Math.max(0, y), r.height) - coveredTop();
          scrollTo({ top, behavior: m.smooth ? "smooth" : "instant" });
          break;
        }
        case "hash": {
          const h = m.hash;
          if (d.placement !== "tab" || typeof h !== "string" || h.length > 1024 || (h !== "" && !h.startsWith("#"))) break;
          if (h !== location.hash) history.replaceState(history.state, "", location.pathname + location.search + h);
          break;
        }
        case "navigate":
          try {
            navigate(m.path);
          } catch (err) {
            console.warn(err);
          }
          break;
        case "fetch":
          request(d.api, m.request ?? {}).then(
            (answer) => port.postMessage({ type: "fetch", id: m.id, answer }),
            (err) => port.postMessage({ type: "fetch", id: m.id, error: String(err?.message ?? err) }),
          );
          break;
      }
    };
    addEventListener("message", onReady);
    slot.replaceChildren(frame);
  });
}

const dataEl = document.getElementById("k-entity");
const data = {
  entity: dataEl ? JSON.parse(dataEl.textContent) : null,
  entityRef: dataEl?.dataset.ref ?? "",
  catalogPath: dataEl?.dataset.catalog ?? "",
};

for (const slot of document.querySelectorAll("[data-k-ext]")) {
  const d = slot.dataset;
  const ctxData = { ...data, plugin: d.plugin, basePath: d.base, apiBase: d.api };
  const mount = d.isolation === "native" ? mountNative : mountFrame;
  mount(slot, d, ctxData).catch((err) => failed(slot, err));
}
