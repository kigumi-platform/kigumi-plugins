// Runs inside the sandboxed frame of an entity extension (see
// extensions.js). It asks the page for the extension, imports its module,
// creates its element with a kigumi context bridged to the page, and keeps
// the frame as tall as its content. As the frame never scrolls (the page
// does), it is told which part of it is in view, scrolling requests go to
// the page and a tab's fragment is kept in step with the page's.

// The frame has an opaque origin, where Web Storage throws. Libraries that
// expect it get a store that lasts as long as the frame.
function memoryStorage() {
  const m = new Map();
  return {
    get length() {
      return m.size;
    },
    key: (i) => [...m.keys()][i] ?? null,
    getItem: (k) => (m.has(String(k)) ? m.get(String(k)) : null),
    setItem: (k, v) => void m.set(String(k), String(v)),
    removeItem: (k) => void m.delete(String(k)),
    clear: () => m.clear(),
  };
}
for (const name of ["localStorage", "sessionStorage"]) {
  try {
    void window[name];
  } catch {
    try {
      Object.defineProperty(window, name, { value: memoryStorage(), configurable: true });
    } catch {
      // Left as it is: the library has to cope.
    }
  }
}

// entityPath is the page of the entity ref, or of one of its extension tabs
// ("<plugin>/<id>"), as in extensions.js.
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

// scrollerAbove reports whether el sits in a scrolling box inside the frame.
function scrollerAbove(el) {
  let p = el.parentElement ?? el.getRootNode().host;
  while (p && p !== document.body && p !== document.documentElement) {
    const o = getComputedStyle(p).overflowY;
    if ((o === "auto" || o === "scroll") && p.scrollHeight > p.clientHeight) return true;
    p = p.parentElement ?? p.getRootNode().host;
  }
  return false;
}

// scrollTarget is the frame offset that scrollIntoView(arg) brings to the top
// of the visible part v, or null when nothing has to move.
function scrollTarget(el, arg, v) {
  const r = el.getBoundingClientRect();
  const top = r.top + window.scrollY;
  const bottom = top + r.height;
  const block = arg === false ? "end" : arg && typeof arg === "object" ? (arg.block ?? "start") : "start";
  switch (block) {
    case "end":
      return bottom - v.height;
    case "center":
      return top + r.height / 2 - v.height / 2;
    case "nearest":
      if (top >= v.top && bottom <= v.top + v.height) return null;
      return top < v.top || r.height > v.height ? top : bottom - v.height;
    default:
      return top;
  }
}

// ViewportObserver is an IntersectionObserver on the window (no root),
// worked out from the viewport the page reports. In a cross-origin frame the
// browser's own ignores rootMargin for the window, and the frame's window is
// all of the frame, so scroll spies and lazy loading would see every part as
// in view.
const NativeIntersectionObserver = window.IntersectionObserver;
const viewportObservers = new Set();

function marginPx(v, size) {
  return v.endsWith("%") ? (parseFloat(v) / 100) * size : parseFloat(v) || 0;
}

class ViewportObserver {
  #callback;
  #margin;
  #targets = new Map(); // target -> last {crossed, intersecting}

  constructor(callback, options = {}) {
    this.#callback = callback;
    this.root = null;
    this.rootMargin = String(options.rootMargin ?? "0px");
    const [t, r = t, b = t, l = r] = this.rootMargin.trim().split(/\s+/);
    this.#margin = [t, r, b, l];
    const th = options.threshold ?? 0;
    this.thresholds = (Array.isArray(th) ? th : [th]).map(Number).sort((a, b) => a - b);
  }

  observe(target) {
    if (this.#targets.has(target)) return;
    this.#targets.set(target, null);
    viewportObservers.add(this);
    queueIntersections();
  }

  unobserve(target) {
    this.#targets.delete(target);
    if (!this.#targets.size) viewportObservers.delete(this);
  }

  disconnect() {
    this.#targets.clear();
    viewportObservers.delete(this);
  }

  takeRecords() {
    return [];
  }

  check(v) {
    const width = document.documentElement.clientWidth;
    const [mt, mr, mb, ml] = this.#margin;
    // The root is the part in view, in document coordinates, grown or
    // shrunk by rootMargin.
    const root = {
      top: v.top - marginPx(mt, v.height),
      bottom: v.top + v.height + marginPx(mb, v.height),
      left: -marginPx(ml, width),
      right: width + marginPx(mr, width),
    };
    const entries = [];
    for (const [target, last] of this.#targets) {
      const r = target.getBoundingClientRect();
      const top = Math.max(r.top + scrollY, root.top);
      const bottom = Math.min(r.bottom + scrollY, root.bottom);
      const left = Math.max(r.left + scrollX, root.left);
      const right = Math.min(r.right + scrollX, root.right);
      const intersecting = target.isConnected && bottom >= top && right >= left;
      const area = r.width * r.height;
      const ratio = !intersecting ? 0 : area ? ((right - left) * (bottom - top)) / area : 1;
      const crossed = intersecting ? this.thresholds.filter((th) => ratio >= th).length : 0;
      if (last && last.crossed === crossed && last.intersecting === intersecting) continue;
      this.#targets.set(target, { crossed, intersecting });
      entries.push({
        target,
        time: performance.now(),
        isIntersecting: intersecting,
        intersectionRatio: ratio,
        boundingClientRect: r,
        intersectionRect: intersecting
          ? new DOMRect(left - scrollX, top - scrollY, right - left, bottom - top)
          : new DOMRect(),
        rootBounds: new DOMRect(root.left - scrollX, root.top - scrollY, root.right - root.left, root.bottom - root.top),
      });
    }
    if (entries.length) this.#callback(entries, this);
  }
}

let viewportNow = { top: 0, height: 0 };
let intersectionsQueued = false;
function queueIntersections() {
  if (intersectionsQueued) return;
  intersectionsQueued = true;
  requestAnimationFrame(() => {
    intersectionsQueued = false;
    for (const o of viewportObservers) o.check(viewportNow);
  });
}

if (NativeIntersectionObserver) {
  window.IntersectionObserver = function IntersectionObserver(callback, options) {
    return options?.root ? new NativeIntersectionObserver(callback, options) : new ViewportObserver(callback, options);
  };
  window.IntersectionObserver.prototype = NativeIntersectionObserver.prototype;
}

// The fill layout (a tab): the frame is the size of the area in view and
// scrolls its own document, but only once the page is at its end (pageAtEnd)
// or while it is scrolled down, so that scrolling first moves the page, as
// on a page of one piece, and scrolling back up returns to it.
let fillMessage = () => {};
// gutter is the width the frame's scrollbar takes beside its document.
let gutter = 0;
function startFill(port, onScroll) {
  let pageAtEnd = false;
  const html = document.documentElement;
  html.style.scrollbarGutter = "stable";
  html.style.scrollbarWidth = "thin";
  const probe = document.createElement("div");
  probe.style.cssText = "position:absolute;visibility:hidden;width:100px;overflow-y:scroll;scrollbar-width:thin";
  document.body.append(probe);
  gutter = probe.offsetWidth - probe.clientWidth;
  probe.remove();
  const update = () => {
    html.style.overflowY = pageAtEnd || scrollY > 0 ? "auto" : "hidden";
  };
  update();
  let scrolled = false;
  addEventListener(
    "scroll",
    () => {
      // Scrolled by code (a fragment, scrollIntoView) with the page short
      // of its end: the page brings the frame fully into view.
      if (scrollY > 0 && !pageAtEnd) port.postMessage({ type: "pin" });
      // The page sends scrolling up here while the frame is scrolled down.
      if (scrollY > 0 !== scrolled) {
        scrolled = scrollY > 0;
        port.postMessage({ type: "scrolled", scrolled });
      }
      update();
      onScroll();
    },
    { passive: true },
  );
  // Scroll keys the frame cannot use, while it may not scroll or at its
  // ends, move the page.
  addEventListener("keydown", (e) => {
    if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || !SCROLL_KEYS.has(e.key)) return;
    if (e.target?.closest?.("input, textarea, select, [contenteditable]:not([contenteditable=false])")) return;
    const dy = keyDelta(e.key, e.shiftKey, innerHeight);
    const canScroll = html.style.overflowY === "auto";
    const atTop = scrollY <= 0;
    const atBottom = scrollY >= html.scrollHeight - innerHeight - 1;
    const up = dy != null ? dy < 0 : e.key === "Home";
    if (canScroll && !(up ? atTop : atBottom)) return; // the browser scrolls the frame
    e.preventDefault();
    port.postMessage({ type: "keyscroll", dy: dy ?? (up ? -1e6 : 1e6) });
  });
  fillMessage = (m) => {
    if (m.type === "page") {
      pageAtEnd = !!m.atEnd;
      update();
    } else if (m.type === "wheel") {
      const dy = Number(m.dy);
      if (Number.isFinite(dy)) scrollBy({ top: dy, behavior: "instant" });
    } else if (m.type === "key") {
      const dy = keyDelta(m.key, m.shift, innerHeight);
      scrollBy({ top: dy ?? (m.key === "End" ? html.scrollHeight : 0), behavior: "smooth" });
    }
  };
}

const SCROLL_KEYS = new Set(["ArrowDown", "ArrowUp", "PageDown", "PageUp", " ", "Home", "End"]);

// keyDelta is how far a scroll key moves a window of the given height, or
// null for one that moves to an end. extensions.js has the same function.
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

// overWindow keeps the document where it was on the page while the frame
// lies over the whole window (box, the frame's former place: left, top,
// width and the room below it), and puts it back when box is null.
// switchAt is the page's (extensions.js): it makes f the frame's part of a
// change made together with the page at time.
function switchAt(time, f) {
  if (!Number.isFinite(time)) return f();
  const step = (ts) => (performance.timeOrigin + ts >= time ? f() : requestAnimationFrame(step));
  requestAnimationFrame(step);
}

// Until the frame lies over the window, a dialog opening in it is kept
// unseen, rather than shown in the frame's box first.
const unseen = document.createElement("style");
unseen.textContent = ':modal, :modal::backdrop, [aria-modal="true"] { opacity: 0 !important; }';

// overWindow returns the frame's part of lying over the window, made ready
// ahead (it reads the document's styles, which takes time), so that it can
// be made on the agreed frame: box is the frame's former place (left, top,
// width, the room below it and its part in view, shownTop to shownBottom),
// or null to put everything back.
let overUndo = [];
function overWindow(box) {
  if (!box) {
    return () => {
      unseen.remove();
      for (const undo of overUndo.splice(0)) undo();
    };
  }
  const n = (v) => (Number.isFinite(Number(v)) ? Number(v) : 0);
  const left = n(box.left);
  const top = n(box.top);
  const width = n(box.width);
  const below = Math.max(0, n(box.below));
  // The document keeps its width beside the scrollbar it had, whether or
  // not the dialog has hidden the scrollbar.
  const bar = Math.max(gutter, innerWidth - document.documentElement.clientWidth);
  // Parts held to the frame's window stay where they were, at their size.
  const dialogs = openDialogs();
  const held = heldToWindow({ top, bottom: below, left, right: innerWidth - left - width }, dialogs);
  // The document shows only where the frame showed it (not over the page's
  // top bar, say), all but the open dialog: the document moves by left and
  // top, which the shown part is measured against.
  const shown = { left, top: n(box.shownTop), right: left + width, bottom: n(box.shownBottom) };
  const cuts = [];
  for (const el of outsideDialogs(dialogs)) {
    const r = el.getBoundingClientRect();
    const x = r.left + left;
    const y = r.top + top;
    const [l, t, ri, b] = [shown.left - x, shown.top - y, shown.right - x, shown.bottom - y];
    cuts.push([el, `polygon(${l}px ${t}px, ${ri}px ${t}px, ${ri}px ${b}px, ${l}px ${b}px)`]);
  }
  return () => {
    unseen.remove();
    for (const undo of overUndo.splice(0)) undo();
    const s = document.documentElement.style;
    s.marginLeft = `${left}px`;
    s.marginTop = `${top}px`;
    s.marginBottom = `${below}px`;
    s.width = `${Math.max(0, width - bar)}px`;
    // The window's edge, not the document's, is where a scrollbar would be:
    // dialogs centred in the window must not make room for it.
    s.scrollbarGutter = "auto";
    overUndo.push(() => {
      for (const p of ["marginLeft", "marginTop", "marginBottom", "width"]) s[p] = "";
      s.scrollbarGutter = gutter ? "stable" : "";
    });
    for (const [el, prop, value] of held) overUndo.push(setImportant(el, prop, value));
    for (const [el, path] of cuts) overUndo.push(setImportant(el, "clip-path", path));
  };
}

// setImportant sets a style property on el and returns how to undo it.
function setImportant(el, prop, value) {
  const was = el.style.getPropertyValue(prop);
  const priority = el.style.getPropertyPriority(prop);
  el.style.setProperty(prop, value, "important");
  return () => (was ? el.style.setProperty(prop, was, priority) : el.style.removeProperty(prop));
}

// openDialogs lists the open dialogs not in the top layer.
function openDialogs() {
  return [...document.querySelectorAll('[aria-modal="true"]')].filter(
    (el) => !el.closest(":modal") && el.checkVisibility({ visibilityProperty: true }),
  );
}

// outsideDialogs is what to cut to the frame's former place: the document
// when the dialogs are in the top layer, which a cut does not reach, or else
// the body's children that hold no open dialog.
function outsideDialogs(dialogs) {
  if (!dialogs.length) return [document.documentElement];
  return [...document.body.children].filter((el) => !dialogs.some((d) => el.contains(d)));
}

// heldToWindow lists the parts held to the frame's window, outside the open
// dialogs: fixed ones, and sticky ones stuck to it rather than to a box that
// scrolls inside it. Each keeps its size, with its offsets moved by by[side].
function heldToWindow(by, dialogs) {
  const out = [];
  const each = function* (root) {
    for (const el of root.querySelectorAll("*")) {
      yield el;
      if (el.shadowRoot) yield* each(el.shadowRoot);
    }
  };
  const up = (el) => el.parentElement ?? el.getRootNode().host;
  const isPage = (el) => !el || el === document.body || el === document.documentElement;
  const scrolls = (cs) => !/^(visible|clip)$/.test(cs.overflowX) || !/^(visible|clip)$/.test(cs.overflowY);
  // A transform, filter or containment makes a box hold its fixed parts.
  const holds = (cs) =>
    cs.transform !== "none" ||
    cs.perspective !== "none" ||
    cs.filter !== "none" ||
    cs.backdropFilter !== "none" ||
    /paint|layout|strict|content/.test(cs.contain);
  for (const el of each(document)) {
    const cs = getComputedStyle(el);
    if (cs.position !== "sticky" && cs.position !== "fixed") continue;
    if (el.closest(":modal") || dialogs.some((d) => d.contains(el))) continue;
    const test = cs.position === "sticky" ? scrolls : holds;
    let p = up(el);
    while (!isPage(p) && !test(getComputedStyle(p))) p = up(p);
    if (!isPage(p)) continue;
    for (const side of ["top", "bottom", "left", "right"]) {
      if (cs[side].endsWith("px") && by[side]) out.push([el, side, `${parseFloat(cs[side]) + by[side]}px`]);
    }
    out.push([el, "width", cs.width], [el, "height", cs.height]);
  }
  return out;
}

// watchModals tells the page when a modal dialog opens or closes in the
// frame (a modal <dialog>, or anything marked aria-modal), so that the frame
// can lie over the window while it is open.
function watchModals(port) {
  let open = false;
  const visible = (el) => (el.checkVisibility ? el.checkVisibility({ visibilityProperty: true }) : el.isConnected);
  // Checked as the document changes, not on the next frame: the frame must
  // be over the window before the dialog is first painted.
  const check = () => {
    const now = !!document.querySelector("dialog:modal") || [...document.querySelectorAll('[aria-modal="true"]')].some(visible);
    if (now === open) return;
    open = now;
    if (open) document.head.append(unseen);
    else unseen.remove();
    port.postMessage({ type: "modal", open, at: performance.timeOrigin + performance.now() });
  };
  new MutationObserver(check).observe(document, { subtree: true, childList: true, attributes: true, attributeFilter: ["open", "aria-modal", "style", "class", "hidden"] });
}

let started = false;

function start(init, port) {
  const pending = new Map();
  let nextID = 0;
  let el;

  const call = (request) =>
    new Promise((resolve, reject) => {
      const id = ++nextID;
      pending.set(id, { resolve, reject });
      port.postMessage({ type: "fetch", id, request });
    });

  const context = {
    ...init.context,
    async fetch(path, opts = {}) {
      const headers = {};
      new Headers(opts.headers ?? {}).forEach((v, k) => (headers[k] = v));
      const a = await call({ path, method: opts.method ?? "GET", headers, body: opts.body ?? null });
      const noBody = [101, 204, 205, 304].includes(a.status);
      return new Response(noBody ? null : a.body, { status: a.status, statusText: a.statusText, headers: a.headers });
    },
    navigate(path) {
      port.postMessage({ type: "navigate", path });
    },
    entityPath(ref, extension) {
      return entityPath(init.context.catalogPath, ref, extension);
    },
  };

  // scrollHeight is rounded down, which leaves a fraction of a pixel to
  // scroll; the box's own height is not.
  const height = () => Math.ceil(document.documentElement.getBoundingClientRect().height);
  // The height goes first so the page can scroll to content that has only
  // just been laid out.
  const pageScroll = (top, smooth) => {
    if (!Number.isFinite(top)) return;
    port.postMessage({ type: "resize", height: height() });
    port.postMessage({ type: "scroll", top, smooth: !!smooth });
  };
  const scrollArgs = (a, b) => (a && typeof a === "object" ? [Number(a.top), a.behavior === "smooth"] : [Number(b), false]);
  const fill = init.layout === "fill";
  if (fill) {
    startFill(port, () => setViewport(visible));
  } else {
    window.scrollTo = window.scroll = (a, b) => pageScroll(...scrollArgs(a, b));
    window.scrollBy = (a, b) => {
      const [dy, smooth] = scrollArgs(a, b);
      pageScroll(context.viewport.top + dy, smooth);
    };
    const ownScrollIntoView = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (arg) {
      if (scrollerAbove(this)) ownScrollIntoView.call(this, arg);
      const top = scrollTarget(this, arg, context.viewport);
      if (top != null) pageScroll(top, arg?.behavior === "smooth");
    };
  }

  let lastHash = location.hash;
  const reportHash = () => {
    if (location.hash === lastHash) return;
    lastHash = location.hash;
    port.postMessage({ type: "hash", hash: location.hash });
  };
  for (const name of ["pushState", "replaceState"]) {
    const own = history[name];
    history[name] = function (...args) {
      const r = own.apply(this, args);
      reportHash();
      return r;
    };
  }
  const fragmentTarget = () => {
    const id = decodeURIComponent(location.hash.slice(1));
    return id ? document.getElementById(id) : null;
  };
  addEventListener("hashchange", () => {
    reportHash();
    fragmentTarget()?.scrollIntoView();
  });
  // The page was opened at a fragment: scroll to it once the extension has
  // rendered it, as a browser does, unless the extension handled it itself.
  const scrollToFragment = () => {
    if (!location.hash) return;
    const found = () => {
      const t = fragmentTarget();
      if (t && location.hash === init.hash) t.scrollIntoView();
      return !!t || location.hash !== init.hash;
    };
    if (found()) return;
    const mo = new MutationObserver(() => found() && mo.disconnect());
    mo.observe(document.body, { childList: true, subtree: true });
    setTimeout(() => mo.disconnect(), 5000);
  };
  if (init.hash) {
    try {
      history.replaceState(history.state, "", init.hash);
      lastHash = location.hash;
    } catch {
      // The fragment stays the page's own.
    }
  }

  // visible is the part of the frame in view, in the frame's box, as the
  // page reports it; the viewport is that part of the document.
  let visible = init.context.viewport ?? { top: 0, height: 0 };
  const setViewport = (vis) => {
    visible = vis;
    const v = { top: Math.round(scrollY) + vis.top, height: vis.height };
    context.viewport = v;
    viewportNow = v;
    queueIntersections();
    document.documentElement.style.setProperty("--kigumi-viewport-top", `${v.top}px`);
    document.documentElement.style.setProperty("--kigumi-viewport-height", `${v.height}px`);
  };
  setViewport(visible);

  port.onmessage = ({ data: m }) => {
    if (m?.type === "fetch") {
      const p = pending.get(m.id);
      if (!p) return;
      pending.delete(m.id);
      m.error ? p.reject(new TypeError(m.error)) : p.resolve(m.answer);
    } else if (m?.type === "hash") {
      if (typeof m.hash === "string" && m.hash !== location.hash) location.hash = m.hash;
    } else if (m?.type === "page" || m?.type === "key" || m?.type === "wheel") {
      fillMessage(m);
    } else if (m?.type === "over") {
      switchAt(Number(m.at), overWindow(m.box));
    } else if (m?.type === "viewport") {
      setViewport({ top: Number(m.viewport?.top) || 0, height: Number(m.viewport?.height) || 0 });
      el?.dispatchEvent(new CustomEvent("kigumi:viewport", { detail: { viewport: context.viewport } }));
    } else if (m?.type === "theme") {
      document.documentElement.dataset.theme = m.theme;
      context.theme = m.theme;
      el?.dispatchEvent(new CustomEvent("kigumi:theme", { detail: { theme: m.theme } }));
    }
  };

  watchModals(port);

  document.documentElement.dataset.theme = context.theme;
  let queued = false;
  new ResizeObserver(() => {
    if (fill) return queueIntersections();
    if (queued) return;
    queued = true;
    queueIntersections();
    requestAnimationFrame(() => {
      queued = false;
      port.postMessage({ type: "resize", height: height() });
    });
  }).observe(document.body);

  (async () => {
    await import(init.module);
    await customElements.whenDefined(init.element);
    el = document.createElement(init.element);
    el.kigumi = context;
    document.body.append(el);
    port.postMessage({ type: "mounted" });
    scrollToFragment();
  })().catch((err) => port.postMessage({ type: "error", message: String(err?.message ?? err) }));
}

addEventListener("message", (e) => {
  if (started || e.source !== parent || e.data?.type !== "kigumi:init" || !e.ports[0]) return;
  started = true;
  start(e.data, e.ports[0]);
});
parent.postMessage({ type: "kigumi:ready" }, "*");
