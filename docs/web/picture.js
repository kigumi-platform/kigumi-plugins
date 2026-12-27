// Pictures of diagrams, to copy into a document or download: in the light
// theme on a plain background, and complete in themselves. The SVG has its
// colours on each shape, its text as SVG text and its font inside, so it
// looks the same in another tool. It has no HTML in it, which some browsers
// refuse to turn into a PNG and some tools don't show.

const NS = "http://www.w3.org/2000/svg";
const PADDING = 16;
const MAX_PIXELS = 16e6; // what every browser's canvas takes

// inLight runs f, which must not wait for anything, while the page's styles
// are the light theme's. The page is not painted in between.
export function inLight(f) {
  const root = document.documentElement;
  const was = root.getAttribute("data-theme");
  root.setAttribute("data-theme", "light");
  try {
    return f();
  } finally {
    if (was === null) root.removeAttribute("data-theme");
    else root.setAttribute("data-theme", was);
  }
}

const canvas = document.createElement("canvas").getContext("2d", { willReadFrequently: true });

// paint is a CSS colour as SVG 1.1 knows it, #rrggbb, and its opacity.
function paint(color) {
  const m = /^rgba?\((\d+), (\d+), (\d+)(?:, ([\d.]+))?\)$/.exec(color);
  let [r, g, b, a] = m ? [m[1], m[2], m[3], m[4] ?? 1].map(Number) : [];
  if (!m) {
    canvas.clearRect(0, 0, 1, 1);
    canvas.fillStyle = color;
    canvas.fillRect(0, 0, 1, 1);
    [r, g, b, a] = canvas.getImageData(0, 0, 1, 1).data;
    a /= 255;
  }
  return ["#" + [r, g, b].map((v) => v.toString(16).padStart(2, "0")).join(""), a];
}

const SHAPES = "path, rect, circle, ellipse, polygon, polyline, line, text, tspan";
const COPIED = ["stroke-width", "stroke-dasharray", "stroke-linecap", "stroke-linejoin", "opacity"];
const TEXT = ["font-family", "font-size", "font-weight", "font-style", "text-anchor", "dominant-baseline", "alignment-baseline"];

// attributes is how el looks now, as SVG attributes.
function attributes(el) {
  const cs = getComputedStyle(el);
  const out = {};
  for (const p of ["fill", "stroke"]) {
    const v = cs[p];
    if (v === "none" || v.startsWith("url(")) {
      out[p] = v;
      continue;
    }
    const [color, alpha] = paint(v);
    const opacity = alpha * Number(cs[`${p}Opacity`] || 1);
    out[p] = color;
    if (opacity < 1) out[`${p}-opacity`] = String(Math.round(opacity * 1000) / 1000);
  }
  const text = el.matches("text, tspan");
  for (const p of text ? [...COPIED, ...TEXT] : COPIED) {
    const v = cs.getPropertyValue(p);
    if (v && v !== "auto" && v !== "normal") out[p] = v;
  }
  if (el.matches("rect")) for (const p of ["rx", "ry"]) if (/^[\d.]+px$/.test(cs[p])) out[p] = parseFloat(cs[p]);
  if (cs.display === "none" || cs.visibility === "hidden") out.display = "none";
  return out;
}

function svgElement(name, attrs, text) {
  const el = document.createElementNS(NS, name);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  if (text !== undefined) el.textContent = text;
  return el;
}

// lines is the words of an HTML label as the page shows them, a line each,
// where they are on the screen.
function lines(label) {
  const out = [];
  const walker = document.createTreeWalker(label, NodeFilter.SHOW_TEXT);
  const range = document.createRange();
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    let line = null;
    for (let i = 0; i < n.length; i++) {
      range.setStart(n, i);
      range.setEnd(n, i + 1);
      const box = range.getClientRects()[0];
      if (!box || !box.width) continue;
      if (!line || Math.abs(box.top - line.top) > box.height / 2) {
        line = { text: "", left: box.left, top: box.top, right: box.right, height: box.height, style: getComputedStyle(n.parentElement) };
        out.push(line);
      }
      line.text += n.data[i];
      line.right = Math.max(line.right, box.right);
    }
  }
  return out.filter((l) => l.text.trim());
}

// plainText draws an HTML label again as SVG text, with its background.
function plainText(svg, label) {
  const g = svgElement("g", {});
  if (getComputedStyle(label).visibility === "hidden") return g;
  const m = svg.getScreenCTM().inverse();
  const at = (x, y) => new DOMPoint(x, y).matrixTransform(m);
  const scale = m.a;
  const found = lines(label);
  for (const el of label.querySelectorAll("*")) {
    const [color, alpha] = paint(getComputedStyle(el).backgroundColor);
    const box = el.getBoundingClientRect();
    if (!alpha || !box.width || !found.length) continue;
    const p = at(box.left, box.top);
    g.append(svgElement("rect", { x: p.x, y: p.y, width: box.width * scale, height: box.height * scale, fill: color, "fill-opacity": alpha }));
  }
  for (const l of found) {
    const s = l.style;
    canvas.font = `${s.fontStyle} ${s.fontWeight} ${s.fontSize} ${s.fontFamily}`;
    const f = canvas.measureText("x");
    const up = f.fontBoundingBoxAscent / (f.fontBoundingBoxAscent + f.fontBoundingBoxDescent);
    // By its middle, so it stays in place in a tool without the font.
    const p = at((l.left + l.right) / 2, l.top + l.height * up);
    const [fill, alpha] = paint(s.color);
    g.append(svgElement("text", { x: p.x, y: p.y, "text-anchor": "middle", fill, "fill-opacity": alpha, "font-family": s.fontFamily,
      "font-size": s.fontSize, "font-weight": s.fontWeight, "font-style": s.fontStyle }, l.text.trim()));
  }
  return g;
}

// freeze is a drawn diagram as an SVG of its own. svg must be on the page,
// at its own size; styles are read in the light theme.
export function freeze(svg) {
  return inLight(() => {
    const copy = svg.cloneNode(true);
    const from = svg.querySelectorAll(SHAPES);
    copy.querySelectorAll(SHAPES).forEach((el, i) => {
      const attrs = attributes(from[i]);
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
    });
    // A group can be see-through as a whole, such as a Gantt chart's grid.
    const groups = svg.querySelectorAll("g");
    copy.querySelectorAll("g").forEach((el, i) => {
      const cs = getComputedStyle(groups[i]);
      if (cs.opacity !== "1") el.setAttribute("opacity", cs.opacity);
      if (cs.display === "none") el.setAttribute("display", "none");
    });
    const labels = svg.querySelectorAll("foreignObject");
    const text = svgElement("g", {});
    copy.querySelectorAll("foreignObject").forEach((el, i) => {
      text.append(plainText(svg, labels[i]));
      el.remove();
    });
    for (const el of copy.querySelectorAll("style, script")) el.remove();
    for (const el of copy.querySelectorAll("[style], [class]")) {
      el.removeAttribute("style");
      el.removeAttribute("class");
    }
    copy.append(text);
    const vb = svg.viewBox.baseVal;
    const [x, y, w, h] = [vb.x - PADDING, vb.y - PADDING, Math.ceil(vb.width + 2 * PADDING), Math.ceil(vb.height + 2 * PADDING)];
    for (const a of ["style", "class", "aria-roledescription"]) copy.removeAttribute(a);
    copy.setAttribute("xmlns", NS);
    copy.setAttribute("viewBox", `${x} ${y} ${w} ${h}`);
    copy.setAttribute("width", w);
    copy.setAttribute("height", h);
    const [surface] = paint(getComputedStyle(svg.closest(".doc-diagram")).backgroundColor);
    copy.prepend(svgElement("rect", { x, y, width: w, height: h, fill: surface }));
    return { svg: copy, width: w, height: h, font: getComputedStyle(svg).fontFamily };
  });
}

const dataURL = (blob) =>
  new Promise((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(r.result);
    r.onerror = () => reject(r.error);
    r.readAsDataURL(blob);
  });

// fontFaces is the page's own @font-face rules for a font list, with the
// fonts inside: an SVG used as an image can load nothing.
const faces = new Map();
function fontFaces(list) {
  if (!faces.has(list)) faces.set(list, readFaces(list));
  return faces.get(list);
}
async function readFaces(list) {
  const names = list.split(",").map((f) => f.trim().replace(/^["']|["']$/g, ""));
  const out = [];
  for (const sheet of document.styleSheets) {
    let rules;
    try {
      rules = sheet.cssRules;
    } catch {
      continue; // another site's
    }
    for (const r of rules) {
      if (!(r instanceof CSSFontFaceRule)) continue;
      const family = r.style.getPropertyValue("font-family").replace(/^["']|["']$/g, "");
      const src = /url\(["']?([^"')]+)/.exec(r.style.getPropertyValue("src"))?.[1];
      if (!src || !names.includes(family)) continue;
      try {
        const res = await fetch(new URL(src, sheet.href || location.href));
        if (!res.ok) continue;
        const font = await dataURL(await res.blob());
        out.push(`@font-face{font-family:"${family}";font-weight:${r.style.getPropertyValue("font-weight") || "normal"};` +
          `font-style:${r.style.getPropertyValue("font-style") || "normal"};src:url(${font})}`);
      } catch {
        // Drawn in the next font of the list.
      }
    }
  }
  return out.join("");
}

// toText is a frozen diagram as an SVG file.
export async function toText({ svg, font }) {
  const css = await fontFaces(font);
  if (css) svg.prepend(svgElement("style", {}, css));
  return new XMLSerializer().serializeToString(svg);
}

// toPNG draws an SVG file at twice its size, for sharp text.
export async function toPNG(text, width, height) {
  const src = await dataURL(new Blob([text], { type: "image/svg+xml" }));
  // Not img.decode(), which can wait until the window is in view.
  const img = await new Promise((resolve, reject) => {
    const i = new Image();
    i.onload = () => resolve(i);
    i.onerror = () => reject(new Error("no picture"));
    i.src = src;
  });
  const w = width || img.naturalWidth;
  const h = height || img.naturalHeight;
  const scale = Math.min(2, Math.sqrt(MAX_PIXELS / (w * h)));
  const c = document.createElement("canvas");
  c.width = Math.round(w * scale);
  c.height = Math.round(h * scale);
  const g = c.getContext("2d");
  g.fillStyle = "#ffffff";
  g.fillRect(0, 0, c.width, c.height);
  g.drawImage(img, 0, 0, c.width, c.height);
  const blob = await new Promise((resolve, reject) => c.toBlob((b) => (b ? resolve(b) : reject(new Error("no picture"))), "image/png"));
  return { blob, url: await dataURL(blob), width: Math.round(w), height: Math.round(h) };
}

function save(blob, name) {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 60_000);
}

// fileName names a diagram after the heading above it.
function fileName(fig) {
  let heading = "";
  for (const h of document.querySelectorAll(".doc-content :is(h1, h2, h3, h4)")) {
    if (h.compareDocumentPosition(fig) & Node.DOCUMENT_POSITION_FOLLOWING) heading = h.id || h.textContent;
  }
  return heading.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, "-").replace(/^-|-$/g, "") || "diagram";
}

const say = (message, level) => document.querySelector("kigumi-shell")?.notify?.(message, level);

// Pictures by figure, each made once: they don't change with the theme.
const pictures = new WeakMap();

// pictureOf is a figure's {text, png}, made by make(fig), which answers its
// SVG file and size.
export function pictureOf(fig, make) {
  if (!pictures.has(fig)) {
    const p = (async () => {
      const { text, width, height } = await make(fig);
      const picture = { text };
      picture.png = await toPNG(text, width, height).catch(() => null);
      picture.ready = true;
      fig.picture = picture;
      return picture;
    })();
    p.catch(() => pictures.delete(fig));
    pictures.set(fig, p);
  }
  return pictures.get(fig);
}

const png = async (fig, make) => {
  const p = await pictureOf(fig, make);
  if (!p.png) throw new Error("no picture");
  return p.png.blob;
};

// copied shows a tick and "Copied" on a button for a moment, as the shell's
// own copy buttons do. It keeps its width, so those beside it stay in place.
const copying = new WeakSet();
function copied(btn) {
  if (copying.has(btn)) return;
  copying.add(btn);
  const label = btn.textContent;
  btn.style.minWidth = `${btn.getBoundingClientRect().width}px`;
  const tick = svgElement("svg", { "aria-hidden": "true" });
  tick.append(svgElement("use", { href: "/_kigumi/ui/icons.svg#i-check" }));
  btn.replaceChildren(tick, "Copied");
  setTimeout(() => {
    btn.textContent = label;
    btn.style.minWidth = "";
    copying.delete(btn);
  }, 2000);
}

export async function copyImage(fig, make, btn) {
  if (navigator.clipboard?.write && window.ClipboardItem) {
    try {
      // A promise, as Safari wants the call within the click.
      await navigator.clipboard.write([new ClipboardItem({ "image/png": png(fig, make) })]);
      say("Diagram copied", "ok");
      copied(btn);
      return;
    } catch {
      // Not allowed, or no picture: offer the file.
    }
  }
  if (await downloadPNG(fig, make)) say("Your browser can't copy this image, so it was downloaded", "info");
}

// downloadPNG reports whether it saved a PNG, and not the SVG.
export async function downloadPNG(fig, make) {
  try {
    save(await png(fig, make), `${fileName(fig)}.png`);
    return true;
  } catch {
    await downloadSVG(fig, make, "Your browser can't make a PNG of this diagram, so the SVG was downloaded");
    return false;
  }
}

export async function downloadSVG(fig, make, message) {
  try {
    save(new Blob([(await pictureOf(fig, make)).text], { type: "image/svg+xml" }), `${fileName(fig)}.svg`);
    if (message) say(message, "info");
  } catch {
    say("Couldn't download the diagram. Try again.", "error");
  }
}

// copyWithText makes diagrams in a selection copy as pictures between the
// text. makers has how to make each figure's picture.
export function copyWithText(makers) {
  const selected = () => {
    const sel = document.getSelection();
    if (!sel.rangeCount || sel.isCollapsed) return null;
    const range = sel.getRangeAt(0);
    const at = range.commonAncestorContainer;
    const el = at.nodeType === Node.ELEMENT_NODE ? at : at.parentElement;
    // Within one diagram, such as its source, words are meant.
    if (!el || el.closest(".doc-diagram")) return null;
    const figs = [...makers.keys()].filter((f) => f.dataset.drawn !== undefined && range.intersectsNode(f));
    return figs.length ? { sel, range, figs } : null;
  };
  let soon;
  document.addEventListener("selectionchange", () => {
    clearTimeout(soon);
    soon = setTimeout(() => {
      for (const f of selected()?.figs ?? []) pictureOf(f, makers.get(f)).catch(() => {});
    }, 200);
  });
  document.addEventListener("copy", (e) => {
    const s = selected();
    if (!s) return;
    const all = [...document.querySelectorAll(".doc-diagram")];
    const inRange = all.filter((f) => s.range.intersectsNode(f));
    const part = document.createElement("div");
    part.append(s.range.cloneContents());
    // The page's own words, without those in the diagrams.
    for (const f of inRange) f.classList.add("doc-diagram-copying");
    const plain = s.sel.toString().replace(/\n{3,}/g, "\n\n");
    for (const f of inRange) f.classList.remove("doc-diagram-copying");
    const html = () => {
      part.querySelectorAll(".doc-diagram").forEach((el, i) => {
        const p = inRange[i]?.picture?.png;
        if (!p) return el.remove();
        const img = document.createElement("img");
        Object.assign(img, { src: p.url, width: p.width, height: p.height, alt: "Diagram" });
        el.replaceWith(img);
      });
      for (const b of part.querySelectorAll("button")) b.remove();
      for (const a of part.querySelectorAll("a[href]")) a.setAttribute("href", a.href);
      for (const img of part.querySelectorAll("img[src]")) img.setAttribute("src", img.src);
      return part.innerHTML;
    };
    if (s.figs.every((f) => f.picture)) {
      e.clipboardData.setData("text/html", html());
      e.clipboardData.setData("text/plain", plain);
      e.preventDefault();
      return;
    }
    // Copied before the pictures were done: the clipboard waits for them.
    if (!navigator.clipboard?.write || !window.ClipboardItem) return;
    e.preventDefault();
    const later = Promise.allSettled(s.figs.map((f) => pictureOf(f, makers.get(f)))).then(() => new Blob([html()], { type: "text/html" }));
    navigator.clipboard
      .write([new ClipboardItem({ "text/html": later, "text/plain": new Blob([plain], { type: "text/plain" }) })])
      .catch(() => say("Couldn't copy the diagrams. Try again.", "error"));
  });
}
