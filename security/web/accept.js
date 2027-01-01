// The dialog that writes a RiskAcceptance. It saves nothing: the file goes
// through review in the catalog's repository, like any other.

import { highlight } from "/_kigumi/ui/highlight.js";
import { count, DECISIONS, el, nameOf, place, STATES } from "./levels.js";

const MEANS = {
  acceptRisk: "It is a problem, and you live with it for now.",
  notAffected: "It can't be used in this service.",
  falsePositive: "The tool is wrong.",
};

const quoted = (s) => JSON.stringify(s); // a YAML string too
const slug = (s) => s.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 63).replace(/-+$/, "");

function yaml(p, of, v) {
  const out = ["apiVersion: security.kigumi/v1", "kind: RiskAcceptance", "metadata:", `  name: ${slug(`${nameOf(of.entity).split("/").pop()}-${p.id}`)}`, `  namespace: ${v.namespace}`,
    "spec:", `  owner: ${v.owner || "# the group that answers for it"}`, `  problem: ${quoted(p.id)}`];
  if (p.package?.purl) out.push(`  packages: [${quoted(p.package.purl)}]`);
  if (!p.package && p.path) out.push(`  files: [${quoted(p.path)}]`);
  out.push("  appliesTo:", `    entities: [${quoted(of.entity)}]`, `  decision: ${v.decision}`, `  reason: ${quoted(v.reason || "…")}`);
  if (v.until) out.push(`  until: ${quoted(v.until)}`);
  return `${out.join("\n")}\n`;
}

const inDays = (n) => new Date(Date.now() + n * 864e5).toISOString().slice(0, 10);

// accept opens the dialog for problem p of an entity, by the rules the
// plugin has. It resolves when the dialog closes.
export function accept(p, of) {
  const rules = of.acceptance;
  const most = rules.maxDays[p.level];
  const platform = rules.platformOnly.includes(p.level);
  const namespace = platform ? rules.globalNamespaces[0] ?? "" : of.entity.split(":")[1].split("/")[0];
  const decision = el("select", { name: "decision" }, ...Object.entries(DECISIONS).map(([k, w]) => el("option", { value: k }, w)));
  const means = el("p", { class: "k-meta" });
  const reason = el("textarea", { name: "reason", rows: 2, maxlength: 500, required: true, placeholder: "What makes it safe to leave as it is" });
  const until = el("input", { type: "date", name: "until", min: inDays(0), max: inDays(most), value: inDays(Math.min(most, 30)) });
  const limit = el("p", { class: "k-meta" });
  const code = el("code", {});
  const copy = el("button", { type: "button" }, "Copy");
  const save = el("button", { type: "button", class: "secondary" }, "Download");
  const close = el("button", { type: "button", class: "secondary" }, "Close");
  const said = el("span", { class: "k-meta", role: "status" });
  let text = "";
  const draw = () => {
    const risk = decision.value === "acceptRisk";
    means.textContent = MEANS[decision.value];
    until.required = risk;
    risk ? until.setAttribute("max", inDays(most)) : until.removeAttribute("max");
    limit.textContent = risk ? `At most ${count(most, "day", "days")} at ${STATES[p.level][0]}. Then it counts again.` : "Leave it empty for no end.";
    text = yaml(p, of, { decision: decision.value, reason: reason.value.trim(), until: until.value, owner: platform ? "" : of.owner, namespace: namespace || "…" });
    code.replaceChildren(highlight(text, "yaml"));
    said.textContent = "";
  };
  const form = el("form", { class: "k-form" }, el("header", {}, el("h2", {}, "Accept risk")),
    el("p", {}, `${[p.id, place(p)].filter(Boolean).join(" in ")}, for ${nameOf(of.entity)}`),
    platform ? el("p", { class: "k-banner k-tone-warning" }, rules.globalNamespaces.length ? `At ${STATES[p.level][0]} only administrators can decide. Send them this file, for the namespace ${rules.globalNamespaces.join(" or ")}.`
      : `At ${STATES[p.level][0]} only administrators can decide, and none of their namespaces is set up yet. Ask an administrator.`) : null,
    el("label", {}, "Decision", decision), means,
    el("label", {}, "Reason", reason),
    el("label", {}, "Until", until), limit,
    el("p", {}, "Add this file to your catalog's repository. It counts once it is merged."),
    el("details", {}, el("summary", {}, "Show the file"), el("pre", {}, code)),
    el("footer", {}, said, close, save, copy));
  const dialog = el("dialog", { class: "k-dialog" }, form);
  form.addEventListener("submit", (e) => e.preventDefault());
  form.addEventListener("input", draw);
  close.addEventListener("click", () => dialog.close());
  copy.addEventListener("click", async () => {
    if (!form.reportValidity()) return;
    try {
      await navigator.clipboard.writeText(text);
      said.textContent = "Copied.";
    } catch {
      said.textContent = "Couldn't copy. Select the text instead.";
    }
  });
  save.addEventListener("click", () => {
    if (!form.reportValidity()) return;
    const url = URL.createObjectURL(new Blob([text], { type: "application/yaml" }));
    el("a", { href: url, download: `${text.match(/name: (.+)/)[1]}.yaml` }).click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  });
  draw();
  document.body.append(dialog);
  dialog.showModal();
  return new Promise((done) => dialog.addEventListener("close", () => { dialog.remove(); done(); }));
}
