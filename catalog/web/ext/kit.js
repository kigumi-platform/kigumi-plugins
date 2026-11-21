// The kit mode: the element runs in a sandboxed frame out of sight
// (../sandbox/mirror.js), and the page draws a copy of its light DOM in the
// extension's place with its own UI kit, as Atlassian's UI Kit or Slack's
// Block Kit do: the page's styles, scrolling, focus and dialogs. The copy
// keeps to what this file allows, whatever the frame sends: plain HTML and
// SVG elements and the plugin's own custom elements, classes of the kit
// (k-*), no styles, ids, scripts, frames, event handler attributes or unsafe
// URLs. So an extension looks as kigumi does and cannot restyle the page.
// What the user does to the copy is sent to the frame and played back on the
// element's nodes; a link the element lets through is then followed here.
//
// <kigumi-picker> is allowed too, and is the page's own element: it becomes
// the real picker here and makes its calls as the user, so the extension
// never sees the suggestions. The extension reads the value from the input
// it put in the picker (its input and change events, and the input's value
// when it asks); of the picker's own clicks and keys, and kigumi:pick and
// kigumi:remove, nothing reaches it. Its <kigumi-picker-source> children (the
// several sources of one field) are allowed too, with their attributes as
// any element's: the picker reads them when it is built, so what the
// extension changes in them later changes nothing.
//
// <kigumi-entity-ref> is the page's own as well: it previews the entity it
// names from what the catalog answers the user, on the page, so the
// extension never sees the card either.

import { openSandbox } from "./bridge.js";
import { scrollToOffset } from "./shared.js";

const HTML = new Set(
  (
    "a abbr address article aside b bdi bdo blockquote br button caption cite code col colgroup data datalist dd " +
    "del details dfn dialog div dl dt em fieldset figcaption figure footer form h1 h2 h3 h4 h5 h6 header hgroup hr " +
    "i img input ins kbd label legend li main mark menu meter nav ol optgroup option output p pre progress q rp rt " +
    "ruby s samp search section select small span strong sub summary sup table tbody td textarea tfoot " +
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
// Ids would be the page's; styles are the kit's.
const DROPPED_ATTRS = new Set(["id", "style", "srcdoc", "srcset", "autofocus", "contenteditable", "is", "ping", "nonce"]);
// The kit's classes: kit.css (the ui.v1 capability) and nothing else.
const KIT_CLASS = /^(k-[a-z0-9-]+|secondary)$/;
const CALLS = new Set(["focus", "blur", "scrollIntoView", "select", "show", "showModal", "close", "showPopover", "hidePopover", "togglePopover"]);
const MAX_NODES = 50000;
const PICKER = "kigumi-picker";
// A picker's sources, when it has several: its children, read when it is built.
const PICKER_SOURCE = "kigumi-picker-source";
// An entity ref with its preview card.
const ENTITY_REF = "kigumi-entity-ref";
// What the extension hears of a picker: the value changing, and the focus.
const PICKER_EVENTS = new Set(["input", "change", "focusin", "focusout"]);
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

class Mirror {
  #ids = new WeakMap(); // page node -> id
  #nodes = new Map(); // id -> page node
  #handled = new WeakSet();
  #plugin;
  #send;
  #host;
  #link = null; // the link last clicked, until the frame says to follow it
  #labelled = null; // the control a label click is about to click
  #pickers = new WeakMap(); // picker element -> the input it was built with

  constructor(host, plugin, send) {
    this.#host = host;
    this.#plugin = plugin;
    this.#send = send;
    this.#listen(host);
  }

  apply(records) {
    for (const r of Array.isArray(records) ? records : []) {
      try {
        this.#record(r);
      } catch (err) {
        console.warn("kit extension:", err);
      }
    }
    // Nodes no longer in the copy are let go.
    if (this.#nodes.size > MAX_NODES / 2) {
      for (const [id, n] of this.#nodes) if (!n.isConnected) this.#nodes.delete(id);
    }
  }

  #record([kind, a, b, c]) {
    switch (kind) {
      case "root":
        this.#nodes.set("root", this.#host);
        this.#setKids(this.#host, a);
        break;
      case "kids": {
        const el = this.#nodes.get(String(a));
        // A picker owns its children from when it is built.
        if (el && !this.#pickers.has(el)) this.#setKids(el, b);
        break;
      }
      case "attr": {
        const el = this.#nodes.get(String(a));
        if (el instanceof Element && el !== this.#host) this.#setAttr(el, String(b), c);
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
    if (HTML.has(tag) || tag === PICKER || tag === PICKER_SOURCE || tag === ENTITY_REF) return true;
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
    for (const [name, value] of Object.entries(item.props ?? {})) this.#setProp(el, name, value);
    // The picker takes its input when it is added to the page, and builds
    // around it then; the input stays tracked by its id, so what the frame
    // sets on it still gets there.
    if (tag === PICKER && !svg) this.#pickers.set(el, el.querySelector("input"));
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
    // Of classes, only the kit's: the copy is drawn with it.
    if (lower === "class") v = v.split(/\s+/).filter((c) => KIT_CLASS.test(c)).join(" ");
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
      console.warn("kit extension:", err);
    }
  }

  #listen(root) {
    for (const type of EVENTS) root.addEventListener(type, (e) => this.#event(e), { capture: true });
  }

  #event(e) {
    if (this.#handled.has(e)) return;
    this.#handled.add(e);
    const path = e.composedPath();
    let target = path.find((n) => this.#ids.has(n) && n !== this.#host);
    // What is inside a picker is its own: the extension hears the value
    // change and the focus move, as of the input it put in, and no more.
    const picker = path.find((n) => this.#pickers.has(n));
    if (picker) {
      target = this.#pickers.get(picker);
      if (!target || !PICKER_EVENTS.has(e.type) || !this.#ids.has(target)) return;
      // With several values the picker's own text box types too: that is
      // not the value changing.
      if ((e.type === "input" || e.type === "change") && !path.includes(target)) return;
    }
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
  box.className = "ext-kit";
  const host = document.createElement("div");
  box.append(host);
  const frame = document.createElement("iframe");
  frame.className = "ext-sandbox";
  frame.setAttribute("aria-hidden", "true");
  frame.tabIndex = -1;
  let mirror = null;
  await openSandbox({
    frame,
    d,
    data,
    layout: "kit",
    viewportBox: box,
    place: (f) => {
      slot.replaceChildren(box, f);
      // The frame lays the element out at the width it has here.
      new ResizeObserver(() => (f.style.width = `${box.clientWidth}px`)).observe(box);
    },
    onMessage: (m, port) => {
      switch (m?.type) {
        case "mutate":
          mirror ??= new Mirror(host, data.plugin, (x) => port.postMessage(x));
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
