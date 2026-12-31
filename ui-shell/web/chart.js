// The kit's line chart, for numbers that change from day to day:
//
//   import { lineChart } from "/_kigumi/ui/chart.js";
//   box.append(lineChart({
//     label: "Services out of support",
//     points: [{ day: "2026-12-01", ended: 4 }, …],
//     series: [{ key: "ended", name: "Out of support", cls: "k-tone-danger" }],
//   }));
//
// Pointing at it, or the arrow keys, read out a day. The same numbers are in
// a table under it. A series with an at stands out with it (bar.js standOut).
// It draws plain markup with kit classes (.k-chart).

import { formatDate } from "/_kigumi/ui/time.js";

const NS = "http://www.w3.org/2000/svg";
const HEIGHT = 180;
const PAD = { top: 8, right: 8, bottom: 24 };

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) e.setAttribute(k, v);
  e.append(...children);
  return e;
}

function svg(tag, attrs, text) {
  const e = document.createElementNS(NS, tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  if (text != null) e.textContent = text;
  return e;
}

const where = (s) => (s.at == null ? {} : { "data-at": s.at });
const number = (n) => n.toLocaleString("en-US");
// A day alone is that day everywhere, so it is read at noon.
const dayText = (day) => formatDate(new Date(`${day}T12:00:00`));

// ticks are 2 to 5 round numbers from 0 to at least max, whole ones, as
// these are counts.
export function ticks(max) {
  const rough = Math.max(1, max) / 4;
  const unit = 10 ** Math.floor(Math.log10(rough));
  const step = Math.max(1, [1, 2, 5, 10].map((m) => m * unit).find((s) => s >= rough));
  const out = [0];
  while (out.at(-1) < max || out.length < 2) out.push(out.at(-1) + step);
  return out;
}

export function lineChart({ label, points, series }) {
  const last = points.at(-1);
  const legend = el("ul", { class: "k-chart-legend" }, ...series.map((s) => el("li", { class: s.cls, ...where(s) }, `${s.name} `, el("strong", {}, number(last[s.key])))));
  const plot = el("div", { class: "k-chart-plot" });
  const tip = el("div", { class: "k-chart-tip", role: "status" });
  tip.hidden = true;
  const table = el("details", {}, el("summary", { class: "k-meta" }, "Show as a table"));
  table.addEventListener("toggle", () => {
    if (!table.open || table.children.length > 1) return;
    table.append(el("div", { class: "k-chart-table" }, el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Day"), ...series.map((s) => el("th", { class: "k-num" }, s.name)))),
      el("tbody", {}, ...points.toReversed().map((p) => el("tr", {}, el("td", {}, dayText(p.day)), ...series.map((s) => el("td", { class: "k-num" }, number(p[s.key])))))))));
  });
  const figure = el("figure", { class: "k-chart" }, legend, plot, table);

  let at = points.length - 1;
  let show = () => {};
  function draw(width) {
    const ys = ticks(Math.max(...points.flatMap((p) => series.map((s) => p[s.key]))));
    const left = 12 + 8 * number(ys.at(-1)).length;
    const x = (i) => left + ((width - left - PAD.right) * i) / Math.max(1, points.length - 1);
    const y = (n) => PAD.top + (HEIGHT - PAD.top - PAD.bottom) * (1 - n / ys.at(-1));
    const root = svg("svg", { width, height: HEIGHT, viewBox: `0 0 ${width} ${HEIGHT}`, role: "img", tabindex: 0,
      "aria-label": `${label}: ${series.map((s) => `${s.name} ${number(last[s.key])}`).join(", ")}. Arrow keys read other days.` });
    for (const n of ys) {
      root.append(svg("line", { class: "k-chart-grid", x1: left, x2: width - PAD.right, y1: y(n), y2: y(n) }),
        svg("text", { x: left - 6, y: y(n) + 4, "text-anchor": "end" }, number(n)));
    }
    root.append(svg("text", { x: left, y: HEIGHT - 6 }, dayText(points[0].day)), svg("text", { x: width - PAD.right, y: HEIGHT - 6, "text-anchor": "end" }, dayText(last.day)));
    // The first series is drawn last: it is on top where lines meet.
    for (const [i, s] of [...series.entries()].reverse()) {
      // Drawn again for another width, the one that stands out still does.
      const on = legend.children[i].classList.contains("k-on") ? " k-on" : "";
      root.append(svg("polyline", { class: `k-chart-line ${s.cls}${on}`, ...where(s), points: points.map((p, i) => `${x(i)},${y(p[s.key])}`).join(" ") }));
    }
    const mark = svg("g", { visibility: "hidden" });
    root.append(mark);
    show = (i) => {
      at = Math.max(0, Math.min(points.length - 1, i));
      const p = points[at];
      mark.replaceChildren(svg("line", { class: "k-chart-cross", x1: x(at), x2: x(at), y1: PAD.top, y2: HEIGHT - PAD.bottom }),
        ...series.toReversed().map((s) => svg("circle", { class: `k-chart-dot ${s.cls}`, cx: x(at), cy: y(p[s.key]), r: 4 })));
      mark.setAttribute("visibility", "visible");
      tip.replaceChildren(el("strong", {}, dayText(p.day)), ...series.map((s) => el("div", { class: s.cls }, `${s.name} `, el("strong", {}, number(p[s.key])))));
      tip.hidden = false;
      const half = tip.offsetWidth / 2;
      tip.style.left = `${Math.max(half, Math.min(width - half, x(at)))}px`;
    };
    const hide = () => {
      mark.setAttribute("visibility", "hidden");
      tip.hidden = true;
    };
    root.addEventListener("pointermove", (e) => {
      const r = root.getBoundingClientRect();
      show(Math.round(((e.clientX - r.left - left) / (width - left - PAD.right)) * (points.length - 1)));
    });
    root.addEventListener("pointerleave", () => document.activeElement !== root && hide());
    root.addEventListener("focus", () => root.matches(":focus-visible") && show(points.length - 1));
    root.addEventListener("blur", hide);
    root.addEventListener("keydown", (e) => {
      const to = { ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: points.length - 1 }[e.key];
      if (to == null) return;
      e.preventDefault();
      show(to);
    });
    plot.replaceChildren(root, tip);
  }
  let was = 0;
  new ResizeObserver(([e]) => {
    const w = Math.floor(e.contentRect.width);
    if (w > 0 && w !== was) draw((was = w));
  }).observe(plot);
  return figure;
}
