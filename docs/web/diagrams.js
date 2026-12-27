// Diagrams on a docs page. Mermaid ones are drawn in the reader's browser
// with the bundled Mermaid (loaded only by pages that have one), in the
// kit's colours, and drawn again when the theme changes. Mermaid runs with
// securityLevel strict: labels are text, no click handlers or links, and its
// SVG goes through its own sanitizer. A diagram that cannot be drawn shows
// why, with its source. Those in languages drawn on the server (D2…) are
// images, switched to the page's theme here.

import { copyImage, copyWithText, downloadPNG, downloadSVG, freeze, inLight, toText } from "./picture.js";

const MERMAID = new URL("vendor/mermaid-12.2.0/mermaid.esm.min.mjs", import.meta.url).href;

// The catalog's kind colours, so diagrams' series match the relation graph.
const SERIES = ["#2563eb", "#7c3aed", "#059669", "#ea580c", "#0891b2", "#db2777", "#ca8a04", "#4f46e5", "#65a30d", "#6b7280"];

let mermaid;
let drawn = 0;

// rgb turns any CSS colour (color-mix, oklab…) into #rrggbb, which Mermaid's
// colour maths understands.
const ctx = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
function rgb(color) {
  ctx.clearRect(0, 0, 1, 1);
  ctx.fillStyle = "#000";
  ctx.fillStyle = color;
  ctx.fillRect(0, 0, 1, 1);
  const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data;
  return "#" + [r, g, b].map((v) => v.toString(16).padStart(2, "0")).join("");
}

// token is a kit token's colour as the page shows it now.
function token(expr) {
  const probe = document.createElement("span");
  probe.style.color = expr;
  document.body.append(probe);
  const c = getComputedStyle(probe).color;
  probe.remove();
  return rgb(c);
}

function dark() {
  const t = document.documentElement.dataset.theme;
  return t === "dark" || (t !== "light" && matchMedia("(prefers-color-scheme: dark)").matches);
}

// theme is Mermaid's base theme in the kit's colours: cards like the relation
// graph's on the page's surface, muted edges, the primary colour for accents.
function theme() {
  const isDark = dark();
  const surface = token(isDark ? "color-mix(in oklab, var(--k-surface), white 5%)" : "var(--k-surface)");
  const fg = token("var(--k-fg)");
  const muted = token("var(--k-muted)");
  const line = token("var(--k-line)");
  const soft = token("var(--k-soft)");
  const border = token(`color-mix(in oklab, var(--k-fg) ${isDark ? 16 : 13}%, var(--k-surface))`);
  const edge = token("color-mix(in oklab, var(--k-muted) 60%, var(--k-line))");
  const primary = token("var(--k-primary)");
  const font = getComputedStyle(document.body).fontFamily;
  const tint = (c) => token(`color-mix(in oklab, ${c} ${isDark ? 24 : 14}%, var(--k-surface))`);
  const vars = {
    darkMode: isDark,
    fontFamily: font,
    fontSize: "13px",
    background: token("var(--k-bg)"),
    primaryColor: surface,
    primaryBorderColor: border,
    primaryTextColor: fg,
    secondaryColor: soft,
    secondaryBorderColor: border,
    secondaryTextColor: fg,
    tertiaryColor: soft,
    tertiaryBorderColor: line,
    tertiaryTextColor: fg,
    mainBkg: surface,
    nodeBorder: border,
    nodeTextColor: fg,
    textColor: fg,
    titleColor: fg,
    lineColor: edge,
    defaultLinkColor: edge,
    edgeLabelBackground: surface,
    clusterBkg: soft,
    clusterBorder: line,
    noteBkgColor: soft,
    noteBorderColor: line,
    noteTextColor: fg,
    actorBkg: surface,
    actorBorder: border,
    actorTextColor: fg,
    actorLineColor: edge,
    signalColor: muted,
    signalTextColor: fg,
    labelBoxBkgColor: soft,
    labelBoxBorderColor: line,
    labelTextColor: fg,
    loopTextColor: muted,
    activationBkgColor: tint(primary),
    activationBorderColor: primary,
    sequenceNumberColor: token("var(--k-primary-fg)"),
    errorBkgColor: tint(token("var(--k-danger)")),
    errorTextColor: token("var(--k-danger)"),
    pieStrokeColor: surface,
    pieOuterStrokeColor: line,
    pieTitleTextColor: fg,
    pieSectionTextColor: "#ffffff",
    pieLegendTextColor: fg,
    gridColor: line,
    doneTaskBkgColor: soft,
    doneTaskBorderColor: line,
    taskBkgColor: tint(primary),
    taskBorderColor: primary,
    activeTaskBkgColor: tint(primary),
    activeTaskBorderColor: primary,
    critBkgColor: tint(token("var(--k-danger)")),
    critBorderColor: token("var(--k-danger)"),
    todayLineColor: primary,
    sectionBkgColor: soft,
    altSectionBkgColor: surface,
    sectionBkgColor2: soft,
    taskTextColor: fg,
    taskTextDarkColor: fg,
    taskTextOutsideColor: fg,
    // Git graph branches, mind map and timeline levels, journey sections.
  };
  SERIES.forEach((c, i) => {
    vars[`pie${i + 1}`] = c;
    vars[`git${i}`] = c;
    vars[`cScale${i}`] = tint(c);
    vars[`cScaleLabel${i}`] = fg;
    vars[`cScalePeer${i}`] = c;
  });
  return vars;
}

function init(themeVariables = theme()) {
  mermaid.initialize({
    startOnLoad: false,
    securityLevel: "strict",
    suppressErrorRendering: true,
    theme: "base",
    fontSize: 13,
    look: "classic", // the kit draws its own shadows (docs.css)
    themeVariables,
    // Mermaid wraps a label only when it measures exactly wrappingWidth, which
    // it never does on a display scaled to, say, 175%: then it cuts it off.
    themeCSS: "foreignObject > div { white-space: break-spaces !important; overflow-wrap: break-word; }",
    flowchart: { wrappingWidth: 200, minNodeWidth: 90, curve: "basis", padding: 13, nodeSpacing: 22, rankSpacing: 40 },
    sequence: { width: 88, height: 40, actorMargin: 16, boxMargin: 7, messageFontSize: 13, actorFontSize: 13, noteFontSize: 13, mirrorActors: false },
  });
}

// Mermaid has one configuration for the page, so drawing takes turns.
let turn = Promise.resolve();
function inTurn(f) {
  const mine = turn.then(f);
  turn = mine.catch(() => {});
  return mine;
}

// mermaidPicture draws a figure's diagram again in the light theme, out of
// sight, as an SVG file.
async function mermaidPicture(fig) {
  const box = document.createElement("div");
  box.className = "doc-content doc-diagram-offscreen";
  box.setAttribute("aria-hidden", "true");
  try {
    const frozen = await inTurn(async () => {
      init(inLight(theme));
      try {
        const { svg } = await mermaid.render(`doc-diagram-${++drawn}`, fig.dataset.source);
        box.innerHTML = `<figure class="doc-diagram"><div class="doc-diagram-view">${svg}</div></figure>`;
      } finally {
        init();
      }
      document.body.append(box);
      const el = box.querySelector("svg");
      const vb = el.viewBox.baseVal;
      el.removeAttribute("style");
      el.setAttribute("width", String(vb.width));
      el.setAttribute("height", String(vb.height));
      return freeze(el);
    });
    return { text: await toText(frozen), width: frozen.width, height: frozen.height };
  } finally {
    box.remove();
  }
}

// imagePicture is a server-drawn diagram's own SVG, in the light theme, on
// white: the page shows behind it here, and could be dark elsewhere.
async function imagePicture(fig) {
  const u = new URL(fig.querySelector(".doc-diagram-scroll > img").getAttribute("src"), location.href);
  u.searchParams.delete("theme");
  const res = await fetch(u);
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  const svg = new DOMParser().parseFromString(await res.text(), "image/svg+xml").documentElement;
  if (svg.localName !== "svg") throw new Error("not an SVG");
  const [x, y] = svg.getAttribute("viewBox")?.trim().split(/[\s,]+/) ?? [0, 0];
  const white = document.createElementNS(svg.namespaceURI, "rect");
  for (const [k, v] of Object.entries({ x, y, width: "100%", height: "100%", fill: "#ffffff" })) white.setAttribute(k, v);
  svg.prepend(white);
  return { text: new XMLSerializer().serializeToString(svg) };
}

// How to make each figure's picture.
const makers = new Map();

function button(label, className = "doc-diagram-btn") {
  const b = document.createElement("button");
  b.type = "button";
  b.className = className;
  b.textContent = label;
  return b;
}

// menuItem is a row of a diagram's menu; its words are in a span of their
// own, to change without the icon.
function menuItem(icon, label, className) {
  const b = button("", className);
  b.innerHTML = `<svg aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-${icon}"/></svg><span></span>`;
  b.lastChild.textContent = label;
  return b;
}

// fullSize shows a diagram at its own size in a dialog, scrolling as needed.
function fullSize(fig) {
  const img = fig.querySelector(".doc-diagram-scroll > img");
  const svg = fig.querySelector(".doc-diagram-view svg");
  if (!svg && !img) return;
  const dialog = document.createElement("dialog");
  dialog.className = "doc-diagram doc-diagram-full"; // the diagram styles apply here too
  dialog.setAttribute("aria-label", "Diagram");
  const close = button("Close");
  close.addEventListener("click", () => dialog.close());
  const body = document.createElement("div");
  body.className = "doc-diagram-full-body";
  if (img) {
    const copy = img.cloneNode();
    copy.removeAttribute("loading");
    body.append(copy);
  } else {
    const copy = svg.cloneNode(true);
    const vb = svg.viewBox.baseVal;
    copy.removeAttribute("style");
    if (vb?.width) {
      copy.setAttribute("width", String(Math.ceil(vb.width)));
      copy.setAttribute("height", String(Math.ceil(vb.height)));
    }
    // Keep the diagram's own styles, which select its id.
    copy.id = `${svg.id}-full`;
    for (const st of copy.querySelectorAll("style")) st.textContent = st.textContent.replaceAll(`#${svg.id}`, `#${copy.id}`);
    body.append(copy);
  }
  dialog.append(close, body);
  // Keep Close off the vertical scrollbar, whose width the browser decides.
  const gutter = new ResizeObserver(() => dialog.style.setProperty("--doc-scrollbar", `${body.offsetWidth - body.clientWidth}px`));
  gutter.observe(body);
  dialog.addEventListener("close", () => {
    gutter.disconnect();
    dialog.remove();
  });
  dialog.addEventListener("click", (e) => e.target === dialog && dialog.close());
  document.body.append(dialog);
  dialog.showModal();
}

// draw draws one diagram figure from its source.
async function draw(fig) {
  const source = fig.dataset.source;
  const id = fig.dataset.id || (fig.dataset.id = `doc-diagram-${++drawn}`);
  let view = fig.querySelector(".doc-diagram-view");
  try {
    const { svg } = await mermaid.render(id, source);
    if (!view) {
      view = document.createElement("div");
      view.className = "doc-diagram-view";
      fig.querySelector(".doc-diagram-scroll").append(view);
    }
    // Mermaid's own sanitizer has cleaned it (securityLevel strict), and the
    // page's CSP runs no inline script or handler should anything slip by.
    view.innerHTML = svg;
    // At its own size, as the relation graph's cards are. One a little too
    // wide shrinks to fit; a wider one scrolls, so its text stays readable.
    const el = view.querySelector("svg");
    const vb = el?.viewBox.baseVal;
    if (vb?.width) {
      const least = Math.ceil(vb.width * 0.8);
      const fits = view.parentElement.clientWidth >= least;
      el.style.maxWidth = fits ? "100%" : "none";
      el.style.minWidth = fits ? `${least}px` : "";
      el.style.height = fits ? "auto" : "";
      el.setAttribute("width", String(Math.ceil(vb.width)));
      el.setAttribute("height", String(Math.ceil(vb.height)));
    }
    fig.classList.remove("doc-diagram-error");
    fig.querySelector(".doc-diagram-why")?.remove();
    fig.dataset.drawn = "";
  } catch (err) {
    document.getElementById(id)?.remove();
    document.getElementById(`d${id}`)?.remove();
    view?.remove();
    fig.classList.add("doc-diagram-error");
    let why = fig.querySelector(".doc-diagram-why");
    if (!why) {
      why = document.createElement("p");
      why.className = "doc-diagram-why";
      fig.prepend(why);
    }
    // A parse error's first line says where, its last what was expected;
    // the lines between point at the source, shown below anyway.
    const lines = String(err?.message ?? err).split("\n").filter((l) => l.trim() && !/^[-\s^]*$/.test(l));
    const msg = lines.length > 1 && lines[0].endsWith(":") ? `${lines[0]} ${lines.at(-1)}` : lines[0];
    why.textContent = `Couldn't draw this diagram: ${msg}`;
    fig.querySelector("pre").hidden = false;
    const src = fig.querySelector(".doc-diagram-source");
    src?.setAttribute("aria-pressed", "true");
    if (src) src.lastChild.textContent = "Hide source";
    delete fig.dataset.drawn;
  }
}

// setUp gives a figure its toolbar and keeps its source.
function setUp(fig) {
  // The diagram scrolls in a box of its own, so the toolbar and source stay
  // put when a wide one scrolls.
  const scroll = document.createElement("div");
  scroll.className = "doc-diagram-scroll";
  const img = fig.querySelector(":scope > img");
  if (img) scroll.append(img);
  fig.prepend(scroll);
  fig.classList.add("doc-diagram-live");
  const pre = fig.querySelector("pre");
  fig.dataset.source = pre.textContent;
  pre.hidden = true;
  const bar = document.createElement("div");
  bar.className = "doc-diagram-bar";
  const src = menuItem("code", "Show source", "doc-diagram-source");
  src.addEventListener("click", () => {
    pre.hidden = !pre.hidden;
    src.setAttribute("aria-pressed", String(!pre.hidden));
    src.lastChild.textContent = pre.hidden ? "Show source" : "Hide source";
  });
  src.setAttribute("aria-pressed", "false");
  const full = button("Full size");
  full.classList.add("doc-diagram-open");
  full.addEventListener("click", () => fullSize(fig));
  const make = img ? imagePicture : mermaidPicture;
  makers.set(fig, make);
  const copy = button("Copy image");
  copy.classList.add("doc-diagram-open");
  copy.addEventListener("click", () => copyImage(fig, make, copy));
  const asPNG = menuItem("download", "Download PNG", "doc-diagram-save");
  asPNG.addEventListener("click", () => downloadPNG(fig, make));
  const asSVG = menuItem("download", "Download SVG", "doc-diagram-save");
  asSVG.addEventListener("click", () => downloadSVG(fig, make));
  const more = document.createElement("details");
  more.className = "k-menu";
  more.innerHTML = '<summary aria-label="More actions for this diagram" title="More actions"><svg aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-more"/></svg></summary><div></div>';
  more.lastChild.append(asPNG, asSVG, src);
  bar.append(copy, full, more);
  fig.append(bar);
}

// onTheme calls f when the page turns light or dark.
function onTheme(f) {
  let last = dark();
  const changed = () => {
    if (dark() === last) return;
    last = dark();
    f();
  };
  new MutationObserver(changed).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  matchMedia("(prefers-color-scheme: dark)").addEventListener("change", changed);
}

// themed is a server-drawn diagram's image URL for the page's theme.
function themed(src) {
  const u = new URL(src, location.href);
  if (dark()) u.searchParams.set("theme", "dark");
  else u.searchParams.delete("theme");
  return u.pathname + u.search;
}

// showImages sets up diagrams drawn on the server (images), in the page's
// theme.
export function showImages(figures) {
  const swap = () => {
    for (const fig of figures) {
      const img = fig.querySelector(".doc-diagram-scroll > img");
      img.setAttribute("src", themed(img.getAttribute("src")));
    }
  };
  for (const fig of figures) {
    setUp(fig);
    fig.dataset.drawn = "";
  }
  swap();
  onTheme(swap);
}

export async function drawAll(figures) {
  mermaid = (await import(MERMAID)).default;
  init();
  for (const fig of figures) setUp(fig);
  for (const fig of figures) await inTurn(() => draw(fig));
  // Draw again in the other theme's colours.
  onTheme(async () => {
    await inTurn(() => init());
    for (const fig of figures) await inTurn(() => draw(fig));
  });
}

copyWithText(makers);
