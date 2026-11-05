// The page side is ../ext/remote.js.

// The remote layout: the element lives here, out of sight, and the page
// draws a copy of its tree (extensions.js), keeping to what it allows.
// startMirror sends the tree, its shadow roots and every change to them, and
// plays back on the element's own nodes what the user does to the copy, so
// that the element's code runs as it would on the page. Calls the copy must
// make itself (focus, scrolling into view, showing a dialog) go to the page.
const SVG_NS = "http://www.w3.org/2000/svg";

export function startMirror(port) {
  const ids = new WeakMap(); // node -> id
  const nodes = new Map(); // id -> node
  const known = new Set(); // ids the page has
  const shadows = new WeakMap(); // element -> its shadow root, open or closed
  let root = null;
  let nextId = 0;

  const ownAttachShadow = Element.prototype.attachShadow;
  Element.prototype.attachShadow = function (init) {
    const sr = ownAttachShadow.call(this, init);
    shadows.set(this, sr);
    if (root) {
      watch(sr);
      lateShadows.add(this);
      queue();
    }
    return sr;
  };

  const idOf = (n) => {
    if (n instanceof ShadowRoot) return ids.has(n.host) ? `${ids.get(n.host)}#s` : undefined;
    return ids.get(n);
  };
  const assign = (n) => {
    let id = ids.get(n);
    if (id == null) {
      id = String(++nextId);
      ids.set(n, id);
    }
    nodes.set(id, n);
    known.add(id);
    return id;
  };
  // props are the element's state that its attributes do not show.
  const props = (n) => {
    const p = {};
    if (n instanceof HTMLInputElement) {
      p.value = n.value;
      if (n.type === "checkbox" || n.type === "radio") p.checked = n.checked;
    } else if (n instanceof HTMLTextAreaElement || n instanceof HTMLSelectElement) {
      p.value = n.value;
    } else if (n instanceof HTMLDialogElement && n.open) {
      p.dialog = n.matches(":modal") ? "modal" : "open";
    }
    return p;
  };
  const serialize = (n) => {
    if (n.nodeType === Node.TEXT_NODE) return { id: assign(n), text: n.data };
    if (n.nodeType !== Node.ELEMENT_NODE) return null;
    const out = { id: assign(n), tag: n.localName, attrs: {}, props: props(n) };
    if (n.namespaceURI === SVG_NS) out.svg = true;
    for (const a of n.attributes) out.attrs[a.name] = a.value;
    out.kids = kidsOf(n);
    const sr = shadows.get(n) ?? n.shadowRoot;
    if (sr) {
      watch(sr);
      out.shadow = kidsOf(sr);
    }
    return out;
  };
  // A child the page has is sent by its id; a new one in full.
  const ref = (n) => {
    const id = ids.get(n);
    return id != null && known.has(id) ? { id } : serialize(n);
  };
  const kidsOf = (parent) => [...parent.childNodes].map(ref).filter(Boolean);
  // inTree reports whether n is still in the element's tree.
  const inTree = (n) => {
    for (let p = n; p; p = p instanceof ShadowRoot ? p.host : p.parentNode) if (p === root) return true;
    return false;
  };
  const forget = (n) => {
    const id = ids.get(n);
    if (id == null || !known.has(id)) return;
    known.delete(id);
    nodes.delete(id);
    for (const c of n.childNodes) forget(c);
    const sr = shadows.get(n) ?? n.shadowRoot;
    if (sr) for (const c of sr.childNodes) forget(c);
  };

  // Changes are gathered and sent together, structure first.
  const dirty = new Set(); // parents whose children changed
  const attrs = new Map(); // element -> names of changed attributes
  const texts = new Set();
  const changed = new Map(); // element -> names of changed props
  const lateShadows = new Set();
  const removed = new Set();
  let calls = [];
  let queued = false;
  const queue = () => {
    if (queued) return;
    queued = true;
    queueMicrotask(flush);
  };
  const observer = new MutationObserver((records) => {
    for (const r of records) {
      if (r.type === "childList") {
        dirty.add(r.target);
        for (const n of r.removedNodes) removed.add(n);
      } else if (r.type === "attributes") {
        if (!attrs.has(r.target)) attrs.set(r.target, new Set());
        attrs.get(r.target).add(r.attributeName);
      } else if (r.type === "characterData") {
        texts.add(r.target);
      }
    }
    queue();
  });
  const watched = new WeakSet();
  const watch = (target) => {
    if (watched.has(target)) return;
    watched.add(target);
    observer.observe(target, { subtree: true, childList: true, attributes: true, characterData: true });
  };

  const flush = () => {
    queued = false;
    for (const r of observer.takeRecords()) {
      // Seen on the next round instead; takeRecords keeps order simple.
      void r;
    }
    const records = [];
    for (const parent of dirty) {
      const id = idOf(parent);
      if (id == null || !known.has(id.replace(/#s$/, "")) || !inTree(parent)) continue;
      if (parent === root) records.push(["kids", "root", kidsOf(root)]);
      else records.push(["kids", id, kidsOf(parent)]);
    }
    for (const host of lateShadows) {
      const id = ids.get(host);
      const sr = shadows.get(host);
      if (id != null && known.has(id) && sr && inTree(host)) records.push(["kids", `${id}#s`, kidsOf(sr)]);
    }
    for (const [n, names] of attrs) {
      const id = ids.get(n);
      if (id == null || !known.has(id) || n === root) continue;
      for (const name of names) records.push(["attr", id, name, n.getAttribute(name)]);
    }
    for (const n of texts) {
      const id = ids.get(n);
      if (id != null && known.has(id)) records.push(["text", id, n.data]);
    }
    for (const [n, names] of changed) {
      const id = ids.get(n);
      if (id == null || !known.has(id)) continue;
      const p = props(n);
      for (const name of names) if (name in p) records.push(["prop", id, name, p[name]]);
    }
    for (const n of removed) if (!inTree(n)) forget(n);
    for (const [n, method, args] of calls) {
      const id = ids.get(n);
      if (id != null && known.has(id)) records.push(["call", id, method, args]);
    }
    dirty.clear();
    attrs.clear();
    texts.clear();
    changed.clear();
    lateShadows.clear();
    removed.clear();
    calls = [];
    if (records.length) port.postMessage({ type: "mutate", records });
  };

  // State set by code, which no mutation shows.
  const onProp = (proto, name) => {
    const d = Object.getOwnPropertyDescriptor(proto, name);
    if (!d?.set) return;
    Object.defineProperty(proto, name, {
      ...d,
      set(v) {
        d.set.call(this, v);
        if (!ids.has(this)) return;
        if (!changed.has(this)) changed.set(this, new Set());
        changed.get(this).add(name === "selectedIndex" ? "value" : name);
        queue();
      },
    });
  };
  onProp(HTMLInputElement.prototype, "value");
  onProp(HTMLInputElement.prototype, "checked");
  onProp(HTMLTextAreaElement.prototype, "value");
  onProp(HTMLSelectElement.prototype, "value");
  onProp(HTMLSelectElement.prototype, "selectedIndex");

  // Calls the page makes on its copy. Focus stays with the page: the
  // element's own focus() would only move it into this hidden frame.
  const onCall = (proto, method, own) => {
    const f = proto[method];
    if (typeof f !== "function") return;
    proto[method] = function (...args) {
      const r = own ? f.apply(this, args) : undefined;
      if (ids.has(this)) {
        calls.push([this, method, args.map((a) => (a && typeof a === "object" ? { ...a } : a)).slice(0, 1)]);
        queue();
      }
      return r;
    };
  };
  onCall(HTMLElement.prototype, "focus", false);
  onCall(HTMLElement.prototype, "blur", false);
  onCall(Element.prototype, "scrollIntoView", false);
  onCall(HTMLInputElement.prototype, "select", false);
  onCall(HTMLTextAreaElement.prototype, "select", false);
  onCall(HTMLDialogElement.prototype, "show", true);
  onCall(HTMLDialogElement.prototype, "showModal", true);
  onCall(HTMLDialogElement.prototype, "close", true);
  onCall(HTMLElement.prototype, "showPopover", true);
  onCall(HTMLElement.prototype, "hidePopover", true);
  onCall(HTMLElement.prototype, "togglePopover", true);
  const ownClose = HTMLDialogElement.prototype.close;

  // A navigation here comes from a link or a form the user used on the copy
  // (played back below) and that the element let through: the page goes
  // there. This frame never navigates.
  let replaying = null;
  if (window.navigation) {
    navigation.addEventListener("navigate", (e) => {
      if (e.hashChange) return;
      if (e.cancelable) e.preventDefault();
      if (replaying) port.postMessage({ type: "follow" });
    });
  } else {
    // Without the Navigation API: a link the element let through, last.
    addEventListener("click", (e) => {
      if (!replaying || e.defaultPrevented || !e.composedPath().some((n) => n instanceof HTMLAnchorElement && n.hasAttribute("href"))) return;
      e.preventDefault();
      port.postMessage({ type: "follow" });
    });
    addEventListener("submit", (e) => e.preventDefault());
  }

  const EVENTS = {
    click: PointerEvent,
    dblclick: MouseEvent,
    auxclick: PointerEvent,
    contextmenu: PointerEvent,
    mousedown: MouseEvent,
    mouseup: MouseEvent,
    mouseover: MouseEvent,
    mouseout: MouseEvent,
    keydown: KeyboardEvent,
    keyup: KeyboardEvent,
    input: InputEvent,
    change: Event,
    focusin: FocusEvent,
    focusout: FocusEvent,
  };
  const replay = (m) => {
    const n = nodes.get(String(m.id));
    if (!n) return;
    const state = m.state ?? {};
    if (m.event === "toggle") {
      if (n instanceof HTMLDetailsElement) n.open = !!state.open;
      return;
    }
    if (m.event === "close") {
      if (n instanceof HTMLDialogElement && n.open) ownClose.call(n, typeof state.returnValue === "string" ? state.returnValue : undefined);
      return;
    }
    if (m.event === "submit") {
      if (n instanceof HTMLFormElement) {
        replaying = m;
        try {
          n.requestSubmit();
        } finally {
          replaying = null;
        }
      }
      return;
    }
    const E = EVENTS[m.event];
    if (!E) return;
    const toggles = m.event === "click" && n instanceof HTMLInputElement && (n.type === "checkbox" || n.type === "radio");
    if ("value" in state && "value" in n && !toggles) n.value = state.value;
    // A click toggles a box itself: it starts from the state before it.
    if (toggles && "checked" in state) n.checked = n.type === "radio" ? false : !state.checked;
    replaying = m;
    try {
      n.dispatchEvent(new E(m.event, { ...m.init, bubbles: !!m.bubbles, cancelable: !!m.cancelable, composed: !!m.composed }));
    } finally {
      replaying = null;
    }
    // What the element made of it, should it differ from the page's.
    if (toggles) {
      if (!changed.has(n)) changed.set(n, new Set());
      changed.get(n).add("checked");
      queue();
    }
  };

  return {
    observe(el) {
      root = el;
      ids.set(el, "root");
      nodes.set("root", el);
      known.add("root");
      watch(el);
      const sr = shadows.get(el) ?? el.shadowRoot;
      if (sr) watch(sr);
      port.postMessage({ type: "mutate", records: [["root", kidsOf(el), sr ? kidsOf(sr) : null]] });
    },
    replay,
  };
}
