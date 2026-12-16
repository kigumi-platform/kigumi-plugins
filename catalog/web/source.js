// The entity menu's View YAML and View JSON open the entity's source in a
// dialog over the page, which switches between the formats, copies,
// downloads and links to the full page; Escape, its close button or a click
// beside it closes it. They stay links to that page, which
// a click with a modifier key, or one without this script, opens.

import { openDialog } from "./ext/dialog.js";
import { highlight } from "/_kigumi/ui/highlight.js";

const SVG_NS = "http://www.w3.org/2000/svg";
const FORMATS = [
  ["yaml", "YAML"],
  ["json", "JSON"],
];

function el(tag, text, attrs = {}) {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

// icon is a kigumi sprite icon, as the source page draws its buttons'.
function icon(name) {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("width", "16");
  svg.setAttribute("height", "16");
  const use = document.createElementNS(SVG_NS, "use");
  use.setAttribute("href", `/_kigumi/ui/icons.svg#i-${name}`);
  svg.append(use);
  return svg;
}

function plainClick(e) {
  return e.button === 0 && !e.ctrlKey && !e.metaKey && !e.shiftKey && !e.altKey;
}

// show opens the dialog for a View link: its href is the source page, its
// data-source the entity's name.
function show(link) {
  const page = new URL(link.href);
  const name = link.dataset.source;
  const href = (format, raw) => {
    const u = new URL(page.pathname, location.href);
    if (format !== "yaml") u.searchParams.set("format", format);
    if (raw) u.searchParams.set("raw", "1");
    return u.pathname + u.search;
  };
  const title = document.getElementById("entity-ref")?.textContent || name;
  openDialog({ title: `Source of ${title}`, size: "large" }, (body, close) => {
    body.classList.add("source-dialog");
    // Nothing is lost by closing a view, so a click beside it closes it too.
    const dlg = body.closest("dialog");
    dlg.addEventListener("click", (e) => {
      if (e.target === dlg) close();
    });
    const tabs = el("nav", null, { class: "k-tabs", "aria-label": "Format" });
    const copy = el("button", null, { type: "button", class: "secondary", "data-k-copy": "source-dialog-code" });
    copy.append(icon("copy"), "Copy");
    const download = el("a", "Download");
    const full = el("a", "Open full page");
    const actions = el("div", null, { class: "source-dialog-actions" });
    actions.append(copy, download, full);
    const head = el("div", null, { class: "source-dialog-head" });
    head.append(tabs, actions);
    const code = el("code", null, { id: "source-dialog-code" });
    const pre = el("pre");
    pre.append(code);
    body.append(head, pre);

    let seq = 0;
    const load = async (format) => {
      const n = ++seq;
      tabs.replaceChildren(
        ...FORMATS.map(([f, label]) => {
          const a = el("a", label, { href: href(f, false) });
          if (f === format) a.setAttribute("aria-current", "page");
          a.addEventListener("click", (e) => {
            if (!plainClick(e)) return;
            e.preventDefault();
            load(f);
          });
          return a;
        }),
      );
      download.href = href(format, true);
      download.download = `${name}.${format}`;
      full.href = href(format, false);
      code.textContent = "Loading…";
      try {
        const r = await fetch(href(format, true));
        if (!r.ok) throw new Error(`HTTP ${r.status}`);
        const text = await r.text();
        if (n === seq) code.replaceChildren(highlight(text, format));
      } catch (err) {
        if (n === seq) code.textContent = `The source cannot be read (${err.message}).`;
      }
    };
    load(page.searchParams.get("format") === "json" ? "json" : "yaml");
  }).catch(() => {}); // another dialog is open
}

document.addEventListener("click", (e) => {
  const link = e.target instanceof Element ? e.target.closest("a[data-source]") : null;
  if (!link || !plainClick(e)) return;
  e.preventDefault();
  show(link);
});
