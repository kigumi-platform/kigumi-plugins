// The Workflows pages: the list, and a workflow's form (see form.js).

import { banner, el, runLink, startForm } from "./form.js";
import { sections } from "./groups.js";

const root = document.getElementById("workflows");
const prefix = root.dataset.prefix;
const api = `/api${prefix}/workflows`;

const show = (...nodes) => root.replaceChildren(...nodes);
const crumb = () => el("p", {}, el("a", { href: `${prefix}/` }, "Workflows"));

async function getJSON(path) {
  const res = await fetch(path, { headers: { Accept: "application/json" } });
  const body = await res.json().catch(() => null);
  if (!res.ok) throw new Error(body?.error?.message ?? `Something went wrong (HTTP ${res.status}).`);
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
      s.title ? el("h2", { className: "k-subhead" }, s.title) : null,
      el("div", { className: "k-grid" }, ...s.items.map(card))));
  show(el("h1", {}, "Workflows"), ...(items.length ? parts : [el("p", { className: "k-muted" }, "No workflows yet.")]));
}

async function formPage(namespace, name) {
  await startForm({
    namespace, name,
    entity: new URLSearchParams(location.search).get("entity"),
    call: (path, init) => fetch(api + path, init),
    show,
    history: true,
    top: (workflow) => {
      document.title = workflow.title;
      return [crumb(), el("h1", {}, workflow.title)];
    },
    finish: (run) => [el("p", {}, runLink(run)), el("p", {}, el("a", { href: `${prefix}/` }, "Back to workflows"))],
  });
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
