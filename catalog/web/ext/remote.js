// The remote mode: the element runs in a sandboxed frame out of sight
// (../sandbox/mirror.js), and the page draws a copy of its tree, light and
// shadow, in the extension's place, so that it is part of the page: its
// scrolling, focus and dialogs are the page's own. The copy is in a shadow
// root of its own, with the frame's document styles scoped to it, so its
// ids and styles never reach the rest of the page. It keeps to what this
// file allows, whatever the frame sends: plain HTML and SVG elements and the
// plugin's own custom elements, no scripts, frames, event handler
// attributes or unsafe URLs. What the user does to the copy is sent to the
// frame and played back on the element's nodes; a link the element lets
// through is then followed here.

import { openSandbox } from "./bridge.js";
import { scrollToOffset, visiblePart, watchViewport } from "./shared.js";

const HTML = new Set(
  (
    "a abbr address article aside b bdi bdo blockquote br button caption cite code col colgroup data datalist dd " +
    "del details dfn dialog div dl dt em fieldset figcaption figure footer form h1 h2 h3 h4 h5 h6 header hgroup hr " +
    "i img input ins kbd label legend li main mark menu meter nav ol optgroup option output p pre progress q rp rt " +
    "ruby s samp search section select slot small span strong style sub summary sup table tbody td textarea tfoot " +
    "th thead time tr u ul var wbr"
  ).split(" "),
);
const SVG = new Set(
  (
    "svg g path circle ellipse line polyline polygon rect text tspan defs linearGradient radialGradient stop " +
    "clipPath mask symbol use title desc"
  ).split(" "),
);
const SVG_NS = "http://www.w3.org/2000/svg";
const URL_ATTRS = new Set(["href", "src", "xlink:href", "action", "formaction", "poster", "cite"]);
const DROPPED_ATTRS = new Set(["srcdoc", "srcset", "autofocus", "contenteditable", "is", "ping", "nonce"]);
const CALLS = new Set(["focus", "blur", "scrollIntoView", "select", "show", "showModal", "close", "showPopover", "hidePopover", "togglePopover"]);
const MAX_NODES = 50000;
const MAX_CSS = 8 << 20;
// What the copy's stand-ins for <html> and <body> take of theirs: of their
// styles only custom properties and color-scheme, not what locks or pads
// the frame's own scrolling.
const DOC_ATTR = /^(class|style|dir|lang|data-[a-z0-9-]+)$/;
// .k-view holds what libraries put on <body>: over the part of the
// extension in view, which is its window as a frame's is, so a fixed dialog
// or menu in it is where the user looks.
const SCOPE = `.k-doc, .k-body { display: block; }
.k-doc { container-type: inline-size; }
.k-view { position: absolute; left: 0; right: 0; top: 0; height: 0; contain: layout paint; container-type: size; pointer-events: none; z-index: 1; }
.k-view > * { pointer-events: auto; }`;

function docStyle(v) {
  const from = document.createElement("div").style;
  from.cssText = v;
  const keep = [];
  for (const p of from) if (p.startsWith("--") || p === "color-scheme") keep.push(`${p}: ${from.getPropertyValue(p)}`);
  return keep.join("; ");
}
// What the user does that the element may listen for.
const EVENTS = [
  "click",
  "dblclick",
  "auxclick",
  "contextmenu",
  "mousedown",
  "mouseup",
  "mouseover",
  "mouseout",
  "keydown",
  "keyup",
  "input",
  "change",
  "submit",
  "focusin",
  "focusout",
  "toggle",
  "close",
];
const EVENT_FIELDS = [
  "detail",
  "button",
  "buttons",
  "clientX",
  "clientY",
  "screenX",
  "screenY",
  "offsetX",
  "offsetY",
  "altKey",
  "ctrlKey",
  "metaKey",
  "shiftKey",
  "key",
  "code",
  "location",
  "repeat",
  "isComposing",
  "inputType",
  "data",
];

// safeURL is value when it may stand in an URL attribute of tag, else null:
// a relative URL, http(s), mailto or tel; a raster image as data for src;
// only a fragment for <use>.
function safeURL(name, value, tag) {
  const v = String(value).trim();
  if (tag === "use") return v.startsWith("#") ? v : null;
  if (/^[a-z][a-z0-9+.-]*:/i.test(v)) {
    if (/^(https?|mailto|tel):/i.test(v)) return v;
    if (name === "src" && /^data:image\/(png|gif|jpeg|webp|avif)[;,]/i.test(v)) return v;
    return null;
  }
  return v.startsWith("//") || v.startsWith("\\") ? null : v;
}

// The frame's window is the extension's box, the page's is not: viewport
// units and width media queries in the copy's styles are made to measure
// the copy's containers instead (.k-doc for its width, .k-view for the part
// in view; elsewhere a height unit falls back to the window's, as in the
// frame, which is as tall as the window).
const VIEWPORT_UNIT = /(\d|\.)[dsl]?v(w|h|i|b|min|max)\b/g;
const toContainerUnits = (v) => v.replace(VIEWPORT_UNIT, "$1cq$2");
const WIDTH_MEDIA = /@media\s+(?:(?:only\s+)?screen\s+and\s+)?(\((?:min-|max-)?width\b[^)]*\)(?:\s+and\s+\((?:min-|max-)?width\b[^)]*\))*)\s*\{/g;

// scopeSelector points selectors for the document's top at the copy's
// stand-ins: :root and html at .k-doc, body at .k-body.
function scopeSelector(sel) {
  return sel.replace(/(^|[\s>+~,(])(?::root|html)(?![\w-])/g, "$1.k-doc").replace(/(^|[\s>+~,(])body(?![\w-])/g, "$1.k-body");
}

function scopeRules(rules) {
  for (const r of rules) {
    if (r instanceof CSSStyleRule) {
      r.selectorText = scopeSelector(r.selectorText);
      for (const p of [...r.style]) {
        const v = r.style.getPropertyValue(p);
        const to = toContainerUnits(v);
        if (to !== v) r.style.setProperty(p, to, r.style.getPropertyPriority(p));
      }
    }
    if (r.cssRules) scopeRules(r.cssRules);
  }
}

// Sheets are made once and shared by every copy that uses them (kit.css).
const sheets = new Map(); // base + css -> CSSStyleSheet
function toSheet(css, base, media) {
  const key = `${base}\n${media}\n${css}`;
  let s = sheets.get(key);
  if (!s) {
    s = new CSSStyleSheet({ baseURL: base, media });
    // replaceSync leaves out @import: a sheet brings nothing else in.
    s.replaceSync(css.replace(WIDTH_MEDIA, "@container $1 {"));
    scopeRules(s.cssRules);
    sheets.set(key, s);
  }
  return s;
}

// A linked sheet is read here, from this site only.
const linked = new Map(); // href -> Promise<css>
function loadCSS(href) {
  const u = new URL(href, location.href);
  if (u.origin !== location.origin) return Promise.resolve("");
  if (!linked.has(u.href)) {
    linked.set(
      u.href,
      fetch(u.href, { credentials: "omit", redirect: "error" })
        .then((r) => (r.ok && /^text\/css\b/.test(r.headers.get("content-type") ?? "") ? r.text() : ""))
        .catch(() => ""),
    );
  }
  return linked.get(u.href);
}

class Mirror {
  #ids = new WeakMap(); // page node -> id
  #nodes = new Map(); // id -> page node
  #handled = new WeakSet();
  #plugin;
  #send;
  #host;
  #scope;
  #docVersion = 0;
  #link = null; // the link last clicked, until the frame says to follow it
  #labelled = null; // the control a label click is about to click

  // host is the copy's top, in the shadow root scope under the stand-ins
  // for <html> and <body>.
  constructor(scope, host, view, plugin, send) {
    this.#scope = scope;
    this.#host = host;
    this.#plugin = plugin;
    this.#send = send;
    this.#nodes.set("body", view);
    this.#listen(host);
    this.#listen(view);
  }

  apply(records) {
    for (const r of Array.isArray(records) ? records : []) {
      try {
        this.#record(r);
      } catch (err) {
        console.warn("remote extension:", err);
      }
    }
    // Nodes no longer in the copy are let go.
    if (this.#nodes.size > MAX_NODES / 2) {
      for (const [id, n] of this.#nodes) if (!n.isConnected) this.#nodes.delete(id);
    }
  }

  #record([kind, a, b, c, d]) {
    switch (kind) {
      case "doc":
        this.#doc(a);
        break;
      case "root":
        this.#nodes.set("root", this.#host);
        for (const [name, value] of Object.entries(d ?? {})) this.#setAttr(this.#host, name, value);
        this.#setKids(this.#host, a);
        if (Array.isArray(b)) this.#setKids(this.#shadow(this.#host), b);
        break;
      case "kids": {
        const id = String(a);
        const shadow = id.endsWith("#s");
        const el = this.#nodes.get(shadow ? id.slice(0, -2) : id);
        if (!el) break;
        this.#setKids(shadow ? this.#shadow(el) : el, b);
        break;
      }
      case "attr": {
        const el = this.#nodes.get(String(a));
        if (el instanceof Element) this.#setAttr(el, String(b), c);
        break;
      }
      case "text": {
        const n = this.#nodes.get(String(a));
        if (n instanceof Text) n.data = String(b);
        break;
      }
      case "prop": {
        const el = this.#nodes.get(String(a));
        if (el) this.#setProp(el, String(b), c);
        break;
      }
      case "call": {
        const el = this.#nodes.get(String(a));
        if (el instanceof Element && el !== this.#host && CALLS.has(b)) this.#call(el, b, Array.isArray(c) ? c[0] : undefined);
        break;
      }
    }
  }

  // doc takes what changed of the frame's document state: <html>'s and
  // <body>'s attributes onto their stand-ins, and its style sheets, scoped
  // to the copy. Sheets still loading leave the ones before in place.
  #doc(state) {
    const html = this.#scope.querySelector(".k-doc");
    const body = this.#scope.querySelector(".k-body");
    for (const [el, base, attrs] of [[html, "k-doc", state?.html], [body, "k-body", state?.body]]) {
      if (!attrs) continue;
      for (const a of [...el.attributes]) el.removeAttribute(a.name);
      for (const [name, value] of Object.entries(attrs ?? {})) {
        if (!DOC_ATTR.test(name)) continue;
        el.setAttribute(name, name === "style" ? docStyle(String(value)) : String(value));
      }
      el.classList.add(base);
    }
    if (!Array.isArray(state?.sheets)) return;
    const version = ++this.#docVersion;
    const list = state.sheets;
    Promise.all(
      list.map(async (x) => {
        const media = typeof x?.media === "string" ? x.media : "";
        if (typeof x?.href === "string") return { css: await loadCSS(x.href), base: new URL(x.href, location.href).href, media };
        return { css: typeof x?.css === "string" ? x.css : "", base: location.href, media };
      }),
    ).then((got) => {
      if (version !== this.#docVersion) return;
      let size = 0;
      const out = [toSheet(SCOPE, location.href, "")];
      for (const g of got) {
        size += g.css.length;
        if (size > MAX_CSS) break;
        try {
          out.push(toSheet(g.css, g.base, g.media));
        } catch (err) {
          console.warn("remote extension:", err);
        }
      }
      this.#scope.adoptedStyleSheets = out;
    });
  }

  // shadow is el's shadow root in the copy, made on first use.
  #shadow(el) {
    if (el.shadowRoot) return el.shadowRoot;
    try {
      const sr = el.attachShadow({ mode: "open" });
      this.#listen(sr);
      return sr;
    } catch {
      return document.createDocumentFragment(); // an element that cannot have one: its shadow is not shown
    }
  }

  // setKids makes parent's children those listed, moving the nodes the copy
  // has and building new ones, touching no child already in its place (so
  // that focus and typing in it carry on).
  #setKids(parent, list) {
    if (!Array.isArray(list)) return;
    const svg = parent instanceof SVGElement && !(parent instanceof SVGForeignObjectElement);
    const want = [];
    for (const item of list) {
      const n = item && "tag" in item ? this.#build(item, svg) : item && "text" in item ? this.#text(item) : this.#nodes.get(String(item?.id));
      if (n && n !== this.#host && !n.contains(parent)) want.push(n);
    }
    want.forEach((n, i) => {
      if (parent.childNodes[i] !== n) parent.insertBefore(n, parent.childNodes[i] ?? null);
    });
    while (parent.childNodes.length > want.length) parent.lastChild.remove();
  }

  #text(item) {
    const t = document.createTextNode(String(item.text ?? ""));
    this.#keep(item.id, t);
    return t;
  }

  #keep(id, n) {
    if (this.#nodes.size >= MAX_NODES) throw new Error("the extension's tree is too large");
    this.#ids.set(n, String(id));
    this.#nodes.set(String(id), n);
  }

  #allowed(tag, svg) {
    if (svg) return SVG.has(tag);
    if (HTML.has(tag)) return true;
    // The plugin's own custom elements, by the name it owns: drawn as
    // unknown elements here, never as an element the page defines.
    return tag.startsWith(`${this.#plugin}-`) && /^[a-z][a-z0-9]*(-[a-z0-9]+)+$/.test(tag) && !customElements.get(tag);
  }

  #build(item, svgParent) {
    const tag = String(item.tag);
    const svg = !!item.svg && (svgParent || tag === "svg");
    if (!this.#allowed(tag, svg)) return null;
    const el = svg ? document.createElementNS(SVG_NS, tag) : document.createElement(tag);
    this.#keep(item.id, el);
    for (const [name, value] of Object.entries(item.attrs ?? {})) this.#setAttr(el, name, value);
    this.#setKids(el, item.kids);
    if (Array.isArray(item.shadow)) this.#setKids(this.#shadow(el), item.shadow);
    for (const [name, value] of Object.entries(item.props ?? {})) this.#setProp(el, name, value);
    return el;
  }

  #setAttr(el, name, value) {
    const lower = name.toLowerCase();
    if (lower.startsWith("on") || DROPPED_ATTRS.has(lower)) return;
    // A dialog opens by the calls that open it, modal or not.
    if (lower === "open" && el instanceof HTMLDialogElement) return;
    if (value == null) {
      el.removeAttribute(name);
      return;
    }
    let v = String(value);
    if (lower === "style") v = toContainerUnits(v);
    if (URL_ATTRS.has(lower)) {
      v = safeURL(lower, v, el.localName);
      if (v == null) return el.removeAttribute(name);
    }
    try {
      el.setAttribute(name, v);
    } catch {
      // Not an attribute name.
    }
  }

  #setProp(el, name, value) {
    if (name === "value" && (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement || el instanceof HTMLSelectElement)) {
      if (el.value !== String(value)) el.value = String(value);
    } else if (name === "checked" && el instanceof HTMLInputElement) {
      el.checked = !!value;
    } else if (name === "dialog" && el instanceof HTMLDialogElement) {
      this.#call(el, value === "modal" ? "showModal" : "show");
    }
  }

  #call(el, method, arg) {
    if (typeof el[method] !== "function") return;
    try {
      switch (method) {
        case "scrollIntoView":
          if (typeof arg === "boolean") el.scrollIntoView(arg);
          else {
            const pick = (v, ok) => (ok.includes(v) ? v : undefined);
            el.scrollIntoView({
              block: pick(arg?.block, ["start", "center", "end", "nearest"]),
              inline: pick(arg?.inline, ["start", "center", "end", "nearest"]),
              behavior: pick(arg?.behavior, ["auto", "instant", "smooth"]),
            });
          }
          break;
        case "focus":
          el.focus({ preventScroll: !!arg?.preventScroll });
          break;
        case "close":
          el.close(typeof arg === "string" ? arg : undefined);
          break;
        case "showModal":
        case "show":
          if (!el.open) el[method]();
          break;
        default:
          el[method]();
      }
    } catch (err) {
      console.warn("remote extension:", err);
    }
  }

  #listen(root) {
    for (const type of EVENTS) root.addEventListener(type, (e) => this.#event(e), { capture: true });
  }

  #event(e) {
    if (this.#handled.has(e)) return;
    this.#handled.add(e);
    const path = e.composedPath();
    const target = path.find((n) => this.#ids.has(n) && n !== this.#host);
    if (!target) return;
    const toggles = target instanceof HTMLInputElement && (target.type === "checkbox" || target.type === "radio");
    // The frame's own playback of a click on a box or a label makes these.
    if (toggles && (e.type === "input" || e.type === "change")) return;
    if (e.type === "click") {
      if (this.#labelled && target === this.#labelled) return;
      const label = path.find((n) => n instanceof HTMLLabelElement);
      if (label?.control) {
        this.#labelled = label.control;
        setTimeout(() => (this.#labelled = null));
      }
      // A link goes where the frame says, once the element has let it.
      const link = path.find((n) => n instanceof HTMLAnchorElement && n.hasAttribute("href"));
      const plain = e.button === 0 && !e.ctrlKey && !e.metaKey && !e.shiftKey && !e.altKey;
      if (link && plain && link.target !== "_blank") {
        e.preventDefault();
        this.#link = link;
      }
    }
    if (e.type === "submit") {
      e.preventDefault();
      // A submit button's click is played back, which submits there.
      if (e.submitter) return;
    }
    const init = {};
    for (const f of EVENT_FIELDS) if (f in e && typeof e[f] !== "object" && typeof e[f] !== "function") init[f] = e[f];
    const state = {};
    if ("value" in target && (target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement || target instanceof HTMLSelectElement)) state.value = target.value;
    if (toggles) state.checked = target.checked;
    if (target instanceof HTMLDetailsElement) state.open = target.open;
    if (target instanceof HTMLDialogElement) state.returnValue = target.returnValue;
    this.#send({
      type: "event",
      id: this.#ids.get(target),
      event: e.type,
      bubbles: e.bubbles,
      cancelable: e.cancelable,
      composed: e.composed,
      init,
      state,
    });
  }

  // follow goes to the link last clicked, which the frame let through.
  follow() {
    const link = this.#link;
    this.#link = null;
    if (!link?.isConnected) return;
    const u = new URL(link.href, location.href);
    if (!/^(https?|mailto|tel):$/.test(u.protocol)) return;
    location.assign(u.href);
  }
}

export async function mount(slot, d, data) {
  const box = document.createElement("div");
  box.className = "ext-remote";
  // The copy's own scope: stand-ins for the frame's <html> and <body>, and
  // the element's copy in them.
  const scope = box.attachShadow({ mode: "open" });
  scope.adoptedStyleSheets = [toSheet(SCOPE, location.href, "")];
  const html = document.createElement("div");
  html.className = "k-doc";
  const body = document.createElement("div");
  body.className = "k-body";
  // The element's copy, by its own name where the page does not define it.
  const host = document.createElement(customElements.get(d.element) ? "div" : d.element);
  const view = document.createElement("div");
  view.className = "k-view";
  body.append(host, view);
  const placeView = (v) => {
    view.style.top = `${v.top}px`;
    view.style.height = `${v.height}px`;
  };
  html.append(body);
  scope.append(html);
  const frame = document.createElement("iframe");
  frame.className = "ext-sandbox";
  frame.setAttribute("aria-hidden", "true");
  frame.tabIndex = -1;
  let mirror = null;
  await openSandbox({
    frame,
    d,
    data,
    layout: "remote",
    viewportBox: box,
    place: (f) => {
      slot.replaceChildren(box, f);
      placeView(visiblePart(box));
      watchViewport(box, placeView);
      // The frame lays the element out at the width it has here.
      new ResizeObserver(() => (f.style.width = `${box.clientWidth}px`)).observe(box);
    },
    onMessage: (m, port) => {
      switch (m?.type) {
        case "mutate":
          mirror ??= new Mirror(scope, host, view, data.plugin, (x) => port.postMessage(x));
          mirror.apply(m.records);
          break;
        case "follow":
          mirror?.follow();
          break;
        case "scroll":
          scrollToOffset(box, Number(m.top), m.smooth);
          break;
      }
    },
  });
}
