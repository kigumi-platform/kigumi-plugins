// The page side is ../ext/kit.js.

// The kit layout: the element lives here, out of sight, and the page
// draws a copy of its tree with its own UI kit (ext/kit.js), keeping to
// what it allows. startMirror sends the element's light DOM and every change
// to it, and plays back on the element's own nodes what the user does to the
// copy, so that the element's code runs as it would on the page. Calls the
// copy must make itself (focus, scrolling into view, showing a dialog) go to
// the page.
const SVG_NS = "http://www.w3.org/2000/svg";

export function startMirror(port) {
  const ids = new WeakMap(); // node -> id
  const nodes = new Map(); // id -> node
  const known = new Set(); // ids the page has
  let root = null;
  let nextId = 0;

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
    for (let p = n; p; p = p.parentNode) if (p === root) return true;
    return false;
  };
  const forget = (n) => {
    const id = ids.get(n);
    if (id == null || !known.has(id)) return;
    known.delete(id);
    nodes.delete(id);
    for (const c of n.childNodes) forget(c);
  };

  // Changes are gathered and sent together, structure first.
  const dirty = new Set(); // parents whose children changed
  const attrs = new Map(); // element -> names of changed attributes
  const texts = new Set();
  const changed = new Map(); // element -> names of changed props
  const removed = new Set();
  let calls = [];
  let queued = false;
  const queue = () => {
    if (queued) return;
    queued = true;
    queueMicrotask(flush);
  };
  const note = (records) => {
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
  };
  const observer = new MutationObserver((records) => {
    note(records);
    queue();
  });

  const flush = () => {
    queued = false;
    // Changes not yet delivered go with this round, so that a call on a
    // node just added (focusing it) finds it sent.
    note(observer.takeRecords());
    const records = [];
    for (const parent of dirty) {
      const id = ids.get(parent);
      if (id == null || !known.has(id) || !inTree(parent)) continue;
      records.push(["kids", id, kidsOf(parent)]);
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

  // The element moves the page (scrolling) only for the user: shortly after
  // something they did to the copy, a key they pressed or a fragment they
  // went to, so that one scrolling to where it starts on load leaves the
  // page where it is.
  let activeUntil = 0;
  const activate = (ms = 1500) => {
    activeUntil = Math.max(activeUntil, performance.now() + ms);
  };
  const active = () => performance.now() < activeUntil;

  // Calls the page makes on its copy. Focus stays with the page: the
  // element's own focus() would only move it into this hidden frame.
  const onCall = (proto, method, own) => {
    const f = proto[method];
    if (typeof f !== "function") return;
    proto[method] = function (...args) {
      const r = own ? f.apply(this, args) : undefined;
      // A node just added is sent by the time the call is.
      if (root && inTree(this) && (method !== "scrollIntoView" || active())) {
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
  // A link the element let through, once its own handlers have run, is
  // followed by the page. It is caught as a click, not as the navigation it
  // starts: this frame's origin is opaque, so a link to the site is a
  // cross-origin navigation, which the navigate event did not stop (the
  // frame went to the link itself, where it is signed out). A fragment link
  // moves within the frame, whose fragment the page keeps.
  addEventListener("click", (e) => {
    if (!replaying || e.defaultPrevented) return;
    const link = e.composedPath().find((n) => n instanceof HTMLAnchorElement && n.hasAttribute("href"));
    if (!link || link.getAttribute("href").startsWith("#")) return;
    e.preventDefault();
    port.postMessage({ type: "follow" });
  });
  if (window.navigation) {
    navigation.addEventListener("navigate", (e) => {
      if (e.hashChange) return;
      if (e.cancelable) e.preventDefault();
      if (replaying) port.postMessage({ type: "follow" });
    });
  } else {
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
    activate();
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
      observer.observe(el, { subtree: true, childList: true, attributes: true, characterData: true });
      port.postMessage({ type: "mutate", records: [["root", kidsOf(el)]] });
    },
    replay,
    activate,
    active,
  };
}
