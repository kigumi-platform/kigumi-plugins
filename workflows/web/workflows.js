// The Workflows pages: the list, and a workflow's form, one page at a time,
// then a review, then the started run. The server checks everything again.

import { sections } from "./groups.js";

const root = document.getElementById("workflows");
const prefix = root.dataset.prefix;
const api = `/api${prefix}/workflows`;

function el(tag, props = {}, ...children) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else if (k in n && k !== "list") n[k] = v;
    else n.setAttribute(k, v === true ? "" : v);
  }
  n.append(...children.filter((c) => c !== null && c !== undefined));
  return n;
}

const show = (...nodes) => root.replaceChildren(...nodes);
const banner = (text, tone) => el("p", { className: `k-banner${tone ? ` k-tone-${tone}` : ""}`, role: "alert" }, text);
const crumb = () => el("p", {}, el("a", { href: `${prefix}/` }, "Workflows"));

async function getJSON(path) {
  const res = await fetch(path, { headers: { Accept: "application/json" } });
  const body = await res.json().catch(() => null);
  if (!res.ok) throw new Error(body?.error?.message ?? `The server answered ${res.status}.`);
  return body;
}

async function listPage() {
  const { items, categories } = await getJSON(api);
  const card = (w) =>
    el("a", { className: "k-card", href: `${prefix}/${encodeURIComponent(w.namespace)}/${encodeURIComponent(w.name)}` },
      el("h3", {}, w.title),
      w.description ? el("p", { className: "k-muted" }, w.description) : null);
  const parts = sections(items, categories).map((s) =>
    el("section", { className: "wf-group" },
      s.title ? el("h2", {}, s.title) : null,
      el("div", { className: "k-grid" }, ...s.items.map(card))));
  show(el("h1", {}, "Workflows"), ...(items.length ? parts : [el("p", { className: "k-muted" }, "No workflows yet.")]));
}

const label = (f) => f.title || f.name;
const sentence = (s) => `${s[0].toUpperCase()}${s.slice(1)}.`;

// text is how a value reads on the review page.
function text(f, v) {
  if (f.type === "boolean") return v ? "Yes" : "No";
  return v === undefined || v === "" ? "Not set" : String(v);
}

function runId() {
  const b = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

function input(f, value) {
  const id = `f-${f.name}`;
  const common = { id, name: f.name, required: !!f.required && f.type !== "boolean" };
  if (f.enum?.length) {
    const select = el("select", common, f.required ? null : el("option", { value: "" }, "Not set"),
      ...f.enum.map((o) => el("option", { value: String(o) }, String(o))));
    select.value = value === undefined ? "" : String(value);
    return select;
  }
  if (f.type === "boolean") return el("input", { id, name: f.name, type: "checkbox", checked: !!value });
  if (f.type === "integer" || f.type === "number") {
    return el("input", { ...common, type: "number", step: f.type === "integer" ? "1" : "any", min: f.minimum, max: f.maximum, value: value ?? "" });
  }
  const box = el("input", { ...common, type: "text", minLength: f.minLength, maxLength: f.maxLength, value: value ?? "", autocomplete: "off" });
  // Not the pattern attribute: browsers read it in a stricter regex mode and
  // drop a pattern as common as [a-z-] without a word.
  if (f.pattern) {
    const matches = compile(f.pattern);
    const check = () => box.setCustomValidity(box.value === "" || matches(box.value) ? "" : "This does not have the right form.");
    box.addEventListener("input", check);
    check();
  }
  return box;
}

// compile returns a test for pattern; the server has the last word on one
// JavaScript cannot read.
function compile(pattern) {
  try {
    const re = new RegExp(pattern);
    return (v) => re.test(v);
  } catch {
    return () => true;
  }
}

// typed is a prefilled value, which is text, as the field holds it.
function typed(f, text) {
  if (f.type === "boolean") return text === "true";
  return f.type === "integer" || f.type === "number" ? Number(text) : text;
}

function read(f, form) {
  const n = form.elements[f.name];
  if (f.type === "boolean") return n.checked;
  if (n.value === "") return undefined;
  return f.type === "integer" || f.type === "number" ? Number(n.value) : n.value;
}

async function formPage(ns, name) {
  const entityRef = new URLSearchParams(location.search).get("entity");
  const query = entityRef ? `?entity=${encodeURIComponent(entityRef)}` : "";
  const { workflow, pages, canStart, prefill, entity } = await getJSON(`${api}/${encodeURIComponent(ns)}/${encodeURIComponent(name)}${query}`);
  document.title = workflow.title;
  const head = [crumb(), el("h1", {}, workflow.title), workflow.description ? el("p", {}, workflow.description) : null,
    entity ? el("p", { className: "k-muted" }, `For ${entity}`) : null];
  if (!canStart) {
    show(...head.filter(Boolean), banner("You may not start this workflow.", "warning"));
    return;
  }

  const values = {};
  for (const p of pages) for (const f of p.fields) if (f.default !== undefined) values[f.name] = f.default;
  // What the entity fills in is not the user's to change.
  const locked = (f) => Object.hasOwn(prefill, f.name);
  for (const p of pages) for (const f of p.fields) if (locked(f)) values[f.name] = typed(f, prefill[f.name]);
  let errors = {};
  let notice = "";
  let at = 0;
  const id = runId();
  const review = pages.length;

  const steps = () => el("ol", { className: "wf-steps", "aria-label": "Steps" },
    ...[...pages.map((p) => p.title), "Review"].map((title, i) => {
      const body = [el("span", { className: "n" }, String(i + 1)), el("span", {}, title)];
      return el("li", { "aria-current": i === at ? "step" : null },
        i < at ? el("button", { type: "button", onclick: () => go(i) }, ...body) : el("span", { style: "display:contents" }, ...body));
    }));

  // go shows step i and remembers it, so the browser's Back walks the steps.
  function go(i) {
    at = i;
    history.pushState({ step: i }, "");
    draw(true);
  }
  addEventListener("popstate", (e) => {
    at = e.state?.step ?? 0;
    draw(true);
  });
  history.replaceState({ step: 0 }, "");

  function fieldRow(f) {
    const help = f.description ? el("p", { className: "wf-help" }, f.description) : null;
    const error = errors[f.name] ? el("p", { className: "wf-error" }, sentence(errors[f.name])) : null;
    const control = input(f, values[f.name]);
    control.disabled = locked(f);
    if (f.type === "boolean") {
      return el("div", { className: "wf-field wf-check" }, el("label", {}, control, label(f)), help, error);
    }
    return el("div", { className: "wf-field" }, el("label", { htmlFor: control.id }, label(f)), control, help, error);
  }

  function pageForm(p) {
    const heading = el("h2", { tabIndex: -1 }, p.title);
    const form = el("form", {
      className: "k-form", noValidate: false,
      onsubmit: (e) => {
        e.preventDefault();
        for (const f of p.fields) {
          if (!locked(f)) values[f.name] = read(f, form);
          delete errors[f.name];
        }
        go(at + 1);
      },
    }, ...p.fields.map(fieldRow),
    el("div", { className: "wf-nav" },
      at > 0 ? el("button", { type: "button", className: "secondary", onclick: () => history.back() }, "Back") : null,
      el("button", { type: "submit" }, "Next")));
    return el("section", { className: "wf-page" }, heading, form);
  }

  function reviewPage() {
    const heading = el("h2", { tabIndex: -1 }, "Review");
    const groups = pages.flatMap((p, i) => [
      el("h3", {}, p.title, el("button", { type: "button", className: "secondary", onclick: () => go(i) }, "Edit")),
      el("dl", {}, ...p.fields.flatMap((f) => [el("dt", {}, label(f)), el("dd", {}, text(f, values[f.name]))])),
    ]);
    const start = el("button", { type: "button", onclick: () => submit(start) }, "Start workflow");
    return el("section", { className: "wf-page wf-review" }, heading, notice ? banner(notice, "danger") : null, ...groups,
      el("div", { className: "wf-nav" }, el("button", { type: "button", className: "secondary", onclick: () => history.back() }, "Back"), start));
  }

  async function submit(button) {
    button.disabled = true;
    button.textContent = "Starting…";
    notice = "";
    try {
      const res = await fetch(`${api}/${encodeURIComponent(ns)}/${encodeURIComponent(name)}/runs`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id, values }),
      });
      const body = await res.json().catch(() => null);
      if (res.ok) {
        done(body);
        return;
      }
      const fields = body?.error?.fields ?? {};
      errors = fields;
      notice = body?.error?.message ?? `The server answered ${res.status}.`;
      const bad = pages.findIndex((p) => p.fields.some((f) => fields[f.name]));
      if (bad >= 0) go(bad);
      else draw(true);
    } catch {
      notice = "The server cannot be reached. Nothing is lost: try again.";
      draw(true);
    }
  }

  function done(run) {
    const link = el("a", { href: run.href, target: run.external ? "_blank" : null, rel: run.external ? "noopener" : null },
      run.external ? "View the run (opens in a new tab)" : "View the run");
    const heading = el("h2", { tabIndex: -1 }, "Started");
    show(...head.filter(Boolean), el("section", { className: "wf-page" }, heading,
      el("p", {}, `${workflow.title} is running.`), el("p", {}, link),
      el("p", {}, el("a", { href: `${prefix}/` }, "Back to workflows"))));
    heading.focus();
  }

  function draw(focus) {
    const body = at < review ? pageForm(pages[at]) : reviewPage();
    show(...head.filter(Boolean), steps(), body);
    if (focus) body.querySelector("h2").focus();
  }
  draw(false);
}

async function main() {
  const rest = location.pathname.slice(prefix.length).split("/").filter(Boolean).map(decodeURIComponent);
  try {
    if (rest.length === 2) await formPage(rest[0], rest[1]);
    else await listPage();
  } catch (err) {
    show(crumb(), banner(err.message, "danger"));
  }
}

main();
