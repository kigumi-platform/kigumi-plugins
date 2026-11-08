// The entity menu's View YAML and View JSON open the entity's source in a
// dialog over the page, which switches between the formats, copies,
// downloads and links to the full page. They stay links to that page, which
// a click with a modifier key, or one without this script, opens.

import { openDialog } from "./ext/dialog.js";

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
  openDialog({ title: `Source of ${title}`, size: "large" }, (body) => {
    body.classList.add("source-dialog");
    const tabs = el("nav", null, { class: "k-tabs", "aria-label": "Format" });
    const copy = el("button", "Copy", { type: "button", class: "secondary", "data-k-copy": "source-dialog-code" });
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
        if (n === seq) code.textContent = text;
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
