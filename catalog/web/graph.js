// The relations graph (templates/relations.html): zoom, panning, focus on what
// a node touches, a node's details and filters by kind. The page works without
// it: the graph scrolls and its nodes and filters are links.

const ZOOM_MIN = 0.25, ZOOM_MAX = 2, ZOOM_STEP = 1.25, PANEL_ROOM = 340, MORPH_MS = 400;

const NUMBER = /-?\d+(?:\.\d+)?(?:e-?\d+)?/g;
const numbers = (s) => s.match(NUMBER).map(Number);
const ease = (t) => (t < 0.5 ? 4 * t ** 3 : 1 - (2 - 2 * t) ** 3 / 2);

// A graph's parts by what they join, each with the attributes that place it.
const parts = (view) => new Map(
  [...view.querySelectorAll(":scope > .edge, .node:not(.leaving .node)")].map((el) => [
    el.dataset.ref ?? `${el.dataset.from} ${el.dataset.to}`,
    { el, places: el.matches(".node") ? [[el, "transform"]] : [[el.querySelector("path"), "d"], [el.querySelector(".pill"), "transform"]] },
  ]),
);

// capture notes where everything is, for morph to go from.
function capture() {
  const view = document.querySelector(".graph .viewport");
  if (!view) return null;
  const was = parts(view);
  for (const p of was.values()) p.from = p.places.map(([el, attr]) => el.getAttribute(attr));
  return { parts: was, view: view.getAttribute("transform"), labels: [...view.querySelectorAll(":scope > .group-label")] };
}

// morph moves a new graph from where the old one was: what is in both slides
// to its place, what went fades out and what came fades in once there is room.
// It returns a function that leaves the view to the user.
function morph(view, was, signal) {
  if (matchMedia("(prefers-reduced-motion: reduce)").matches) return () => {};
  const now = parts(view);
  const moves = [{ el: view, attr: "transform", from: numbers(was.view), to: view.getAttribute("transform") }];
  const fadeIn = [...view.querySelectorAll(":scope > .group-label")];
  for (const [key, part] of now) {
    const old = was.parts.get(key);
    if (!old) {
      fadeIn.push(part.el);
      continue;
    }
    part.places.forEach(([el, attr], i) => {
      const to = el.getAttribute(attr), from = numbers(old.from[i]);
      if (from.length === numbers(to).length) moves.push({ el, attr, from, to });
    });
  }

  const leaving = document.createElementNS(view.namespaceURI, "g");
  leaving.classList.add("leaving");
  leaving.setAttribute("aria-hidden", "true");
  for (const [key, part] of was.parts) {
    if (!now.has(key)) leaving.append(part.el.closest("a") ?? part.el);
  }
  leaving.append(...was.labels);
  view.prepend(leaving);
  leaving.animate({ opacity: [1, 0] }, { duration: MORPH_MS / 2, fill: "forwards" }).onfinish = () => leaving.remove();
  for (const el of fadeIn) el.animate({ opacity: [0, 1] }, { duration: MORPH_MS / 2, delay: MORPH_MS / 2, fill: "backwards" });

  const begun = performance.now();
  const frame = (time) => {
    if (signal.aborted) return;
    const t = Math.min(1, Math.max(0, (time - begun) / MORPH_MS)), k = ease(t);
    for (const { el, attr, from, to } of moves) {
      let i = 0;
      el.setAttribute(attr, t === 1 ? to : to.replace(NUMBER, (n) => from[i] + (n - from[i++]) * k));
    }
    if (t < 1) requestAnimationFrame(frame);
  };
  frame(begun);
  return () => {
    const i = moves.findIndex((m) => m.el === view);
    if (i >= 0) moves.splice(i, 1);
  };
}

function start(box, signal, was) {
  const svg = box.querySelector("svg");
  const view = svg.querySelector(".viewport");
  const [vx, vy, vw, vh] = svg.getAttribute("viewBox").split(" ").map(Number);
  const nodes = new Map([...svg.querySelectorAll(".node")].map((n) => [n.dataset.ref, n]));
  const edges = [...svg.querySelectorAll(".edge")];
  const side = box.querySelector(".graph-side");
  const panels = new Map([...side.querySelectorAll("section")].map((s) => [s.dataset.ref, s]));
  const zoom = box.querySelector(".zoom");
  const level = zoom.querySelector(".level");
  const fitBtn = zoom.querySelector('[data-zoom="fit"]');

  svg.removeAttribute("viewBox");
  svg.removeAttribute("width");
  svg.removeAttribute("height");
  box.classList.add("live");
  zoom.hidden = false;

  let scale = 1, x = 0, y = 0, fitted = true, selected = null;
  let slid = false; // the graph moved aside for the details, and fits again after
  let settle = null; // lets go of the view while it is still morphing

  const draw = () => {
    settle?.();
    view.setAttribute("transform", `translate(${x} ${y}) scale(${scale})`);
    level.textContent = `${Math.round(scale * 100)}%`;
    fitBtn.disabled = fitted;
  };
  // fit shows the whole graph, never above its natural size.
  const fit = () => {
    scale = Math.min(1, box.clientWidth / vw, box.clientHeight / vh);
    x = (box.clientWidth - vw * scale) / 2 - vx * scale;
    y = (box.clientHeight - vh * scale) / 2 - vy * scale;
    fitted = true;
    draw();
  };
  const zoomBy = (factor, px = box.clientWidth / 2, py = box.clientHeight / 2) => {
    const next = Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, scale * factor));
    x = px - (px - x) * next / scale;
    y = py - (py - y) * next / scale;
    scale = next;
    fitted = slid = false;
    draw();
  };
  zoom.addEventListener("click", (e) => {
    const b = e.target.closest("[data-zoom]");
    if (!b) return;
    if (b.dataset.zoom === "fit") fit();
    else zoomBy(b.dataset.zoom === "in" ? ZOOM_STEP : 1 / ZOOM_STEP);
  });
  // Ctrl and the wheel (or a pinch, which browsers send so) zooms around the
  // pointer; a plain wheel scrolls the page.
  box.addEventListener("wheel", (e) => {
    if (!e.ctrlKey && !e.metaKey) return;
    e.preventDefault();
    const r = box.getBoundingClientRect();
    zoomBy(e.deltaY < 0 ? ZOOM_STEP : 1 / ZOOM_STEP, e.clientX - r.left, e.clientY - r.top);
  }, { passive: false });

  // Dragging pans. Only a real drag takes the pointer, so a click stays one.
  let drag = null, dragged = false;
  box.addEventListener("pointerdown", (e) => {
    if (e.button !== 0 || e.target.closest(".zoom, .graph-side")) return;
    drag = { px: e.clientX, py: e.clientY, x, y, id: e.pointerId };
    dragged = false;
  });
  box.addEventListener("pointermove", (e) => {
    if (!drag) return;
    const dx = e.clientX - drag.px, dy = e.clientY - drag.py;
    if (!dragged && Math.hypot(dx, dy) < 4) return;
    if (!dragged) {
      dragged = true;
      box.setPointerCapture(drag.id);
      box.classList.add("panning");
    }
    x = drag.x + dx;
    y = drag.y + dy;
    fitted = slid = false;
    draw();
  });
  const drop = () => {
    drag = null;
    box.classList.remove("panning");
  };
  box.addEventListener("pointerup", drop);
  box.addEventListener("pointercancel", drop);

  // focus lights up a node, its edges and the nodes at their other ends.
  const focus = (ref) => {
    for (const n of nodes.values()) n.classList.remove("on");
    for (const e of edges) e.classList.remove("on");
    box.classList.toggle("focus", !!ref);
    if (!ref) return;
    nodes.get(ref).classList.add("on");
    for (const e of edges) {
      const { from, to } = e.dataset;
      if (from !== ref && to !== ref) continue;
      e.classList.add("on");
      nodes.get(from === ref ? to : from).classList.add("on");
    }
  };
  const nodeAt = (t) => t.closest?.(".node");
  svg.addEventListener("pointerover", (e) => {
    const n = nodeAt(e.target);
    if (n && !drag) focus(n.dataset.ref);
  });
  svg.addEventListener("pointerout", (e) => {
    if (nodeAt(e.target) && !nodeAt(e.relatedTarget ?? document.body)) focus(selected);
  });
  svg.addEventListener("focusin", (e) => {
    const n = e.target.querySelector?.(".node") ?? nodeAt(e.target);
    if (n) focus(n.dataset.ref);
  });
  svg.addEventListener("focusout", () => focus(selected));

  const close = () => {
    const was = selected;
    if (!was) return;
    selected = null;
    nodes.get(was).classList.remove("selected");
    panels.get(was).hidden = true;
    side.hidden = true;
    focus(null);
    if (slid) {
      slid = false;
      fit();
    }
    return was;
  };
  const select = (ref) => {
    close();
    selected = ref;
    nodes.get(ref).classList.add("selected");
    panels.get(ref).hidden = false;
    side.hidden = false;
    side.scrollTop = 0;
    focus(ref);
    // Slide what is lit clear of the details, as far as there is room to.
    const b = box.getBoundingClientRect();
    const lit = [...nodes.values()].filter((n) => n.classList.contains("on")).map((n) => n.getBoundingClientRect());
    const over = Math.max(...lit.map((r) => r.right)) - (b.right - PANEL_ROOM);
    const room = Math.min(...lit.map((r) => r.left)) - b.left - 16;
    const by = Math.max(0, Math.min(over, room));
    if (by > 0) {
      x -= by;
      slid = fitted;
      fitted = false;
      draw();
    }
    side.focus({ preventScroll: true });
  };
  box.addEventListener("click", (e) => {
    if (e.target.closest(".zoom, .graph-side")) return;
    if (dragged) {
      e.preventDefault();
      dragged = false;
      return;
    }
    const n = nodeAt(e.target);
    if (!n) {
      close();
      return;
    }
    if (e.ctrlKey || e.metaKey || e.shiftKey) return; // a new tab, as for any link
    e.preventDefault();
    select(n.dataset.ref);
  });
  side.querySelector(".graph-close").addEventListener("click", () => close());
  svg.addEventListener("keydown", (e) => {
    const n = nodeAt(e.target);
    if (n?.classList.contains("missing") && (e.key === "Enter" || e.key === " ")) {
      e.preventDefault();
      select(n.dataset.ref);
    }
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    const was = close();
    if (was) (nodes.get(was).closest("a") ?? nodes.get(was)).focus();
  }, { signal });

  fit();
  let width = box.clientWidth, height = box.clientHeight;
  const resized = new ResizeObserver(() => {
    if (box.clientWidth === width && box.clientHeight === height) return;
    width = box.clientWidth;
    height = box.clientHeight;
    if (fitted) fit();
  });
  resized.observe(box);
  signal.addEventListener("abort", () => resized.disconnect());
  if (was) settle = morph(view, was, signal);
}

let running = null;
const boot = (was) => {
  running?.abort();
  running = new AbortController();
  const box = document.querySelector(".graph");
  if (box) start(box, running.signal, was);
};

// The legend's links filter the graph on the server, which lays it out again;
// the new one replaces the old in place. The links work as they are without
// this, and stand in for it if the fetch goes wrong. Clicks wait their turn,
// each using the link of the page before it, so that none undoes another.
const chip = (kind) => [...document.querySelectorAll(".legend a")].find((a) => a.dataset.kind === kind);
const toggle = async (kind) => {
  const { href } = chip(kind);
  try {
    const res = await fetch(href);
    if (!res.ok || res.redirected) throw new Error(res.statusText);
    const page = new DOMParser().parseFromString(await res.text(), "text/html");
    const was = capture();
    document.querySelector(".graph-view").replaceWith(page.querySelector(".graph-view"));
    history.replaceState(null, "", href);
    boot(was);
    chip(kind)?.focus();
  } catch {
    location.href = href;
  }
};
let turns = Promise.resolve();
document.addEventListener("click", (e) => {
  const link = e.target.closest?.(".legend a");
  if (!link || e.ctrlKey || e.metaKey || e.shiftKey) return;
  e.preventDefault();
  link.toggleAttribute("data-off");
  turns = turns.then(() => toggle(link.dataset.kind));
});

boot();
