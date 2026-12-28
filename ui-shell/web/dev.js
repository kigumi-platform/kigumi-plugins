// What a page does while kigumi dev runs core, loaded by shell.js only then:
// it reloads when a plugin came back changed, and shows what didn't build.
// It asks rather than listens on the event stream, which needs a sign-in and
// is gone while core itself restarts.

const URL = "/_kigumi/dev";
export const POLL = 500;
export const POLL_AWAY = 2000; // while core is away
export const SLOW = 1000; // a build this long is mentioned

// stale says whether a page opened pageAge ms ago is older than the last
// change. Both are ages, so the browser's clock needn't agree with core's.
export const stale = (state, pageAge) => Number.isFinite(state?.age) && state.age < pageAge;

const TEXT = {
  "build-failed": (name) => [`${name} didn't build`, "Fix the code and save it. This goes away once it builds."],
  "not-ready": (name) => [`${name} was built, but doesn't run`, "The terminal kigumi dev runs in has its log."],
  "config-rejected": (name) => [`${name} has a problem`, "The settings from before stay in use until you fix it."],
  "restart-needed": (name) => [`Some of ${name} needs a restart`, "Stop kigumi dev and start it again to apply these settings."],
};

// notes are what to show for state, ms after it was given: each with a key
// that changes when it is news again. closed holds the keys closed by hand.
export function notes(state, closed = new Set()) {
  const out = [];
  const building = [];
  for (const p of Array.isArray(state?.plugins) ? state.plugins : []) {
    if (p.state === "building") building.push(p);
    const text = TEXT[p.state]?.(p.name);
    const key = `${p.name} ${p.since}`;
    if (text && !closed.has(key)) out.push({ key, title: text[0], hint: text[1], output: p.output ?? "", tone: p.state === "restart-needed" ? "info" : "danger" });
  }
  return { problems: out, building: building.map((p) => `${p.name} ${p.since}`), names: building.map((p) => p.name) };
}

const CSS = `
:host { position: fixed; right: 1rem; bottom: 1rem; left: 1rem; z-index: 100; display: grid; gap: 0.5rem; justify-items: end;
  font: 0.875rem/1.5 var(--k-font, system-ui, sans-serif); color: var(--k-fg, #1b1b1f); pointer-events: none; }
section { box-sizing: border-box; width: min(44rem, 100%); max-height: 60vh; display: flex; flex-direction: column; gap: 0.5rem; padding: 0.75rem 1rem;
  background: var(--k-surface, #fff); border: 1px solid var(--k-line, #e4e4e7); border-left: 4px solid var(--tone); border-radius: var(--k-radius, 8px);
  box-shadow: 0 8px 30px rgb(0 0 0 / 0.25); pointer-events: auto; }
section.small { width: auto; }
.danger { --tone: var(--k-danger, #c62828); }
.info { --tone: var(--k-info, #2457c5); }
header { display: flex; align-items: start; gap: 1rem; justify-content: space-between; }
h2 { margin: 0; font-size: 1rem; line-height: 1.5; overflow-wrap: anywhere; }
p { margin: 0; color: var(--k-muted, #6b6b76); }
pre { margin: 0; padding: 0.75rem; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; font: 0.8125rem/1.5 var(--k-mono, ui-monospace, monospace);
  background: var(--k-bg, #fafafa); border: 1px solid var(--k-line, #e4e4e7); border-radius: 6px; }
button { font: inherit; color: inherit; background: none; border: 1px solid var(--k-line, #e4e4e7); border-radius: 6px; padding: 0.125rem 0.625rem; cursor: pointer; }
button:focus-visible, pre:focus-visible { outline: 2px solid var(--k-primary, #2457c5); outline-offset: 2px; }
`;

// start follows core until kigumi dev is gone. It never breaks the page.
export function start() {
  const host = document.createElement("kigumi-dev");
  const root = host.attachShadow({ mode: "open" });
  const sheet = new CSSStyleSheet();
  sheet.replaceSync(CSS);
  root.adoptedStyleSheets = [sheet];
  document.body.append(host);

  // What someone typed is not thrown away for them.
  let typed = false;
  addEventListener("input", () => { typed = true; }, true);
  addEventListener("submit", () => { typed = false; }, true);

  const closed = new Set();
  const seen = new Map(); // since when this page saw each build
  let drawn = "";
  let last = null;

  const el = (tag, props = {}, ...children) => {
    const e = Object.assign(document.createElement(tag), props);
    e.append(...children);
    return e;
  };
  const draw = (state, changed) => {
    last = state;
    const n = notes(state, closed);
    for (const k of seen.keys()) if (!n.building.includes(k)) seen.delete(k);
    for (const k of n.building) if (!seen.has(k)) seen.set(k, performance.now());
    const slow = n.names.filter((_, i) => performance.now() - seen.get(n.building[i]) > SLOW);
    const now = JSON.stringify([n.problems, slow, changed]);
    if (now === drawn) return; // keep the scroll place, selection and focus
    drawn = now;
    const out = n.problems.map((p) => {
      const close = el("button", { type: "button", textContent: "Close", onclick: () => { closed.add(p.key); draw(last, changed); } });
      const s = el("section", { className: p.tone }, el("header", {}, el("h2", { textContent: p.title }), close));
      s.setAttribute("role", "alert");
      if (p.output) s.append(el("pre", { textContent: p.output, tabIndex: 0 }));
      s.append(el("p", { textContent: p.hint }));
      return s;
    });
    if (slow.length) {
      const s = el("section", { className: "info small" }, el("p", { textContent: `Building ${slow.join(", ")}…` }));
      s.setAttribute("role", "status");
      out.push(s);
    }
    if (changed) {
      const s = el("section", { className: "info small" }, el("header", {},
        el("p", { textContent: "There is a newer version of this page. Reloading loses what you typed." }),
        el("button", { type: "button", textContent: "Reload", onclick: () => location.reload() })));
      s.setAttribute("role", "status");
      out.push(s);
    }
    root.replaceChildren(...out);
  };

  const ask = async () => {
    if (document.hidden) return; // visibilitychange asks again
    const pageAge = performance.now();
    let wait = POLL;
    try {
      const res = await fetch(URL, { cache: "no-store", headers: { Accept: "application/json" } });
      if (res.status === 404 || res.status === 403) return host.remove(); // kigumi run now
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const state = await res.json();
      const old = stale(state, pageAge);
      if (old && !typed) return location.reload();
      draw(state, old);
    } catch {
      wait = POLL_AWAY;
    }
    timer = setTimeout(ask, wait);
  };
  let timer = setTimeout(ask, 0);
  const again = () => { clearTimeout(timer); timer = setTimeout(ask, 0); };
  document.addEventListener("visibilitychange", again);
  addEventListener("pageshow", (e) => { if (e.persisted) again(); });
}
