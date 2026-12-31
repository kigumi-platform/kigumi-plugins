// Runs inside the sandboxed frame of an entity extension (the page side is
// ../ext/frame.js or ../ext/kit.js). It asks the page for the extension,
// imports its module and creates its element with a kigumi context bridged
// to the page. Then, by the layout the page asks for:
//
// - "fill" (a framed tab): the frame fills the rest of the window and
//   scrolls its own document; a tab's fragment is kept in step with the
//   page's.
// - "grow" (a framed card): the frame is as tall as its content, the page
//   does the scrolling, and the frame is told which part of it is in view.
// - "kit": the frame is out of sight, and the page draws the element's
//   tree itself (mirror.js), playing what the user does back here.
//
// A dialog's frame (kigumi.dialog.open) fills the dialog the page draws, and
// tells how tall its content is, which the dialog grows to.
//
// Except in the kit layout, the frame can draw <kigumi-picker>: the page's
// picker.js runs here with a transport over the port (the page makes its
// picker.v1 calls as the user and keeps its recents), and the icon sprite is
// inline in the document. In the kit layout the page draws the picker.

import { actionOptions } from "../ext/actions.js";
import { notifyOptions } from "../ext/notify.js";
import { combo, shortcut } from "../ext/keys.js";
import { entityPath } from "../ext/paths.js";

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

let started = false;

async function start(init, port) {
  const pending = new Map();
  const bound = new Map(); // keymap id -> {f, combo}
  const actions = new Map(); // action id -> run
  let nextID = 0;
  let el;

  // ask sends the page a request of the given type and resolves with its
  // answer.
  const ask = (type, payload) =>
    new Promise((resolve, reject) => {
      const id = ++nextID;
      pending.set(id, { resolve, reject });
      try {
        port.postMessage({ type, id, ...payload });
      } catch (err) {
        pending.delete(id);
        reject(err);
      }
    });

  // An extension opens dialogs; a dialog's element has the data it was
  // opened with and closes itself.
  const dialog = init.dialog
    ? {
        data: init.dialog.data ?? null,
        close(result) {
          port.postMessage({ type: "dialog-close", result });
        },
      }
    : {
        async open(options) {
          return (await ask("dialog-open", { options })).result;
        },
      };
  // The page does not hear keys pressed while the focus is in the frame:
  // the frame's own shortcuts run here then, the latest bound for a key.
  // Only the user's: the kit layout plays keys back here, which the page
  // has run already.
  addEventListener("keydown", (e) => {
    if (!e.isTrusted) return;
    const c = shortcut(e);
    const b = c && [...bound.values()].findLast((b) => b.combo === c);
    if (!b) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    b.f({ key: e.key, code: e.code, ctrlKey: e.ctrlKey, metaKey: e.metaKey, altKey: e.altKey, shiftKey: e.shiftKey, repeat: e.repeat });
  }, true);

  if (init.dialog) {
    // A dialog's box is padded, as a card's is.
    document.body.style.padding = "1rem";
    // Escape in the frame dismisses the dialog, as it does on the page.
    addEventListener("keydown", (e) => {
      if (e.key === "Escape" && !e.defaultPrevented) dialog.close();
    });
  }

  // The extension's events.on listeners, by id, and whether events
  // arrive, as the page last said.
  const listeners = new Map();
  let liveNow = false;
  const context = {
    ...init.context,
    async fetch(path, opts = {}) {
      const headers = {};
      new Headers(opts.headers ?? {}).forEach((v, k) => (headers[k] = v));
      const { answer: a } = await ask("fetch", { request: { path, method: opts.method ?? "GET", headers, body: opts.body ?? null } });
      const noBody = [101, 204, 205, 304].includes(a.status);
      return new Response(noBody ? null : a.body, { status: a.status, statusText: a.statusText, headers: a.headers });
    },
    navigate(path) {
      port.postMessage({ type: "navigate", path });
    },
    entityPath(ref, extension) {
      return entityPath(init.context.catalogPath, ref, extension);
    },
    dialog,
    // Keyboard shortcuts the page listens for: keys as in "mod+k", f is
    // called with the key's fields. Returns the function that unbinds it.
    keymap: {
      set(keys, f) {
        const id = ++nextID;
        let c = null;
        try {
          c = combo(keys);
        } catch {} // the page says why
        bound.set(id, { f, combo: c });
        port.postMessage({ type: "keymap-set", id, keys: String(keys) });
        return () => {
          if (bound.delete(id)) port.postMessage({ type: "keymap-unset", id });
        };
      },
    },
    // A notice in the page's toasts.
    notify(message, options) {
      const n = notifyOptions(message, options);
      port.postMessage({ type: "notify", message: n.message, tone: n.tone });
    },
    // Live events about the entity (the page's ext/events.js).
    events: {
      get live() {
        return liveNow;
      },
      on(type, f) {
        if (typeof type !== "string" || typeof f !== "function") throw new TypeError("events.on: a type and a function are required");
        const id = ++nextID;
        listeners.set(id, f);
        port.postMessage({ type: "live-on", id, eventType: type });
        return () => {
          if (listeners.delete(id)) port.postMessage({ type: "live-off", id });
        };
      },
    },
    // A question the page asks: resolves with whether the user agreed, or
    // with {confirmed, checked} when it has a checkbox.
    async confirm(options) {
      const o = { ...options };
      if (o.checkbox != null) o.checkbox = { ...o.checkbox };
      const r = (await ask("confirm", { options: o })).result;
      if (o.checkbox == null) return r === true;
      return { confirmed: r?.confirmed === true, checked: r?.checked === true };
    },
  };
  // Tabs and cards add actions to the entity's menu; dialogs do not.
  if (!init.dialog) {
    context.actions = {
      register(action, run) {
        const a = actionOptions(action);
        if (typeof run !== "function") throw new TypeError("actions: run must be a function");
        actions.set(a.id, run);
        port.postMessage({ type: "action-set", action: a });
        return () => {
          if (actions.get(a.id) !== run) return;
          actions.delete(a.id);
          port.postMessage({ type: "action-unset", id: a.id });
        };
      },
    };
  }

  const layout = init.layout;
  // scrollHeight is rounded down, which leaves a fraction of a pixel to
  // scroll; the box's own height is not.
  const root = document.documentElement;
  const tall = () => Math.ceil(root.getBoundingClientRect().height);
  // A dialog that is still growing to its content has a scrollbar, which
  // narrows the content and makes it taller: measure without.
  const height = () => {
    if (!init.dialog) return tall();
    root.style.overflow = "hidden";
    const h = tall();
    root.style.overflow = "";
    return h;
  };
  // In a card the page does the scrolling: scrolling here asks it to bring
  // that offset of the frame to the top of the area in view. The height goes
  // first so that the page can scroll to content just laid out.
  const pageScroll = (top, smooth) => {
    if (!Number.isFinite(top)) return;
    port.postMessage({ type: "resize", height: height() });
    port.postMessage({ type: "scroll", top, smooth: !!smooth });
  };
  const scrollArgs = (a, b) => (a && typeof a === "object" ? [Number(a.top), a.behavior === "smooth"] : [Number(b), false]);
  let mirror = null;
  if (layout === "grow") {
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
  } else if (layout === "kit") {
    mirror = (await import("./mirror.js")).startMirror(port);
    const pageScroll = (top) => mirror.active() && port.postMessage({ type: "scroll", top });
    window.scrollTo = window.scroll = (a, b) => pageScroll(scrollArgs(a, b)[0]);
    window.scrollBy = (a, b) => pageScroll(context.viewport.top + scrollArgs(a, b)[0]);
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
  const toFragment = (t) => t.scrollIntoView();
  addEventListener("hashchange", () => {
    reportHash();
    const t = fragmentTarget();
    if (t) toFragment(t);
  });
  // The page was opened at a fragment: scroll to it once the extension has
  // rendered it, as a browser does, unless the extension handled it itself.
  const scrollToFragment = () => {
    if (!location.hash) return;
    const found = () => {
      const t = fragmentTarget();
      if (t && location.hash === init.hash) toFragment(t);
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

  // visible is the part of the extension in view, in its own box, as the
  // page reports it; the viewport is that part of the document. A framed tab
  // is its own window, all of it in view.
  const setViewport = (vis) => {
    const v = layout === "fill" ? { top: Math.round(scrollY), height: innerHeight } : { top: Math.round(scrollY) + vis.top, height: vis.height };
    context.viewport = v;
    viewportNow = v;
    queueIntersections();
    document.documentElement.style.setProperty("--kigumi-viewport-top", `${v.top}px`);
    document.documentElement.style.setProperty("--kigumi-viewport-height", `${v.height}px`);
  };
  let visible = init.context.viewport ?? { top: 0, height: 0 };
  setViewport(visible);
  if (layout === "fill") addEventListener("scroll", () => setViewport(visible), { passive: true });

  port.onmessage = ({ data: m }) => {
    if (m?.type === "fetch" || m?.type === "dialog" || m?.type === "confirm" || m?.type === "picker") {
      const p = pending.get(m.id);
      if (!p) return;
      pending.delete(m.id);
      m.error ? p.reject(m.type === "fetch" || m.type === "picker" ? new TypeError(m.error) : new Error(m.error)) : p.resolve(m);
    } else if (m?.type === "hash") {
      if (typeof m.hash === "string" && m.hash !== location.hash) {
        mirror?.activate();
        location.hash = m.hash;
      }
    } else if (m?.type === "key") {
      const b = bound.get(m.id);
      if (b) {
        // A key the user pressed: the element may scroll the page for it.
        mirror?.activate();
        b.f(m.key);
      }
    } else if (m?.type === "live-event") {
      liveNow = m.live === true;
      const f = listeners.get(m.id);
      if (f && m.event && typeof m.event.type === "string") f(m.event);
    } else if (m?.type === "live-status") {
      liveNow = m.live === true;
    } else if (m?.type === "keymap" || m?.type === "actions" || m?.type === "live") {
      console.warn(m.error);
    } else if (m?.type === "action") {
      const run = actions.get(m.id);
      if (run) {
        // The user chose it: the element may scroll the page for it.
        mirror?.activate();
        run();
      }
    } else if (m?.type === "event") {
      mirror?.replay(m);
    } else if (m?.type === "viewport") {
      visible = { top: Number(m.viewport?.top) || 0, height: Number(m.viewport?.height) || 0 };
      setViewport(visible);
      el?.dispatchEvent(new CustomEvent("kigumi:viewport", { detail: { viewport: context.viewport } }));
    } else if (m?.type === "theme") {
      document.documentElement.dataset.theme = m.theme;
      context.theme = m.theme;
      el?.dispatchEvent(new CustomEvent("kigumi:theme", { detail: { theme: m.theme } }));
    }
  };

  document.documentElement.dataset.theme = context.theme;
  let queued = false;
  new ResizeObserver(() => {
    queueIntersections();
    if ((layout !== "grow" && !init.dialog) || queued) return;
    queued = true;
    requestAnimationFrame(() => {
      queued = false;
      port.postMessage({ type: "resize", height: height() });
    });
  }).observe(document.body);

  // A dialog keeps the height it has grown to until someone folds a part of
  // it, which its page can't see (ext/dialog.js).
  if (init.dialog) {
    addEventListener("click", (e) => {
      if (e.composedPath().some((n) => n.localName === "summary")) port.postMessage({ type: "refit" });
    }, true);
  }

  // pickerFrame makes <kigumi-picker> work here: the icon sprite goes inline
  // at the start of the body, since a sprite from another origin does not
  // draw in an opaque one, and picker.js takes its calls from the page. The
  // extension starts without either that fails.
  const pickerFrame = async () => {
    try {
      const res = await fetch("/_kigumi/ui/icons.svg");
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const sprite = document.createElement("div");
      sprite.id = "kigumi-icons";
      sprite.setAttribute("aria-hidden", "true");
      sprite.style.display = "none";
      sprite.innerHTML = await res.text();
      document.body.prepend(sprite);
    } catch (err) {
      console.warn("kigumi-picker: no icons:", err);
    }
    try {
      const { configurePicker } = await import("/_kigumi/ui/picker.js");
      // pickerAsk is a request to the page, left when signal aborts.
      const pickerAsk = (payload, signal) => {
        if (signal?.aborted) return Promise.reject(new DOMException("Aborted", "AbortError"));
        return new Promise((resolve, reject) => {
          const answer = ask("picker", payload).then((m) => m.answer);
          const abort = () => reject(new DOMException("Aborted", "AbortError"));
          signal?.addEventListener("abort", abort, { once: true });
          answer.then(resolve, reject).finally(() => signal?.removeEventListener("abort", abort));
        });
      };
      configurePicker({
        async get(path, signal) {
          const a = await pickerAsk({ op: "get", path }, signal);
          const status = Number(a?.status);
          if (!Number.isInteger(status) || status < 200 || status > 599) throw new TypeError("picker: no answer");
          return new Response([204, 205, 304].includes(status) ? null : String(a.body ?? ""), { status });
        },
        sub: async () => (await pickerAsk({ op: "sub" })).sub,
        recents: {
          read: async (key) => (await pickerAsk({ op: "recents-read", key })).list,
          write: async (key, list) => void (await pickerAsk({ op: "recents-write", key, list })),
        },
        icons: "",
      });
    } catch (err) {
      console.warn("kigumi-picker: not available:", err);
    }
  };

  (async () => {
    if (layout !== "kit") await pickerFrame();
    await import(init.module);
    await customElements.whenDefined(init.element);
    el = document.createElement(init.element);
    el.kigumi = context;
    document.body.append(el);
    mirror?.observe(el);
    port.postMessage({ type: "mounted" });
    // The page was opened at a fragment: the element may take a while to
    // render and go there.
    if (init.hash) mirror?.activate(5000);
    scrollToFragment();
  })().catch((err) => port.postMessage({ type: "error", message: String(err?.message ?? err) }));
}

addEventListener("message", (e) => {
  if (started || e.source !== parent || e.data?.type !== "kigumi:init" || !e.ports[0]) return;
  started = true;
  start(e.data, e.ports[0]).catch((err) => e.ports[0].postMessage({ type: "error", message: String(err?.message ?? err) }));
});
// It carries nothing, and the frame can't see its parent's origin.
// nosemgrep: javascript.browser.security.wildcard-postmessage-configuration.wildcard-postmessage-configuration
parent.postMessage({ type: "kigumi:ready" }, "*");
