// Security problems in words: for the page, the card and its dialog.

import { formatDate } from "/_kigumi/ui/time.js";

// STATES are how an entity stands. The first four of LEVELS are a problem's
// too.
export const STATES = {
  fixNow: ["Fix now", "k-tone-danger"],
  fixSoon: ["Fix soon", "k-tone-warning"],
  plan: ["Plan", "k-tone-info"],
  notScanned: ["Not scanned", "k-color-gray"],
  later: ["Later", "k-color-teal"],
  clean: ["No known problems", "k-tone-ok"],
};
export const LEVELS = ["fixNow", "fixSoon", "plan", "later"];

export const KINDS = { vulnerability: "Vulnerability", code: "Code", secret: "Secret", configuration: "Configuration" };
export const DECISIONS = { acceptRisk: "Risk accepted", notAffected: "Not affected", falsePositive: "False positive" };
const IN_TOOL = { accepted: "Accepted", falsePositive: "Marked as a false positive", notAffected: "Marked as not affected", fixed: "Marked as fixed" };

export function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  e.append(...children.filter((c) => c != null && c !== "" && c !== false));
  return e;
}

export const number = (n) => new Intl.NumberFormat().format(n);
export const count = (n, one, many) => `${number(n)} ${n === 1 ? one : many}`;
export const joined = (...parts) => parts.filter(Boolean).join(" · ");
export const capital = (s) => s.charAt(0).toUpperCase() + s.slice(1);

// A date alone is that day everywhere, so it is read at noon.
export const dayText = (day) => formatDate(new Date(`${day}T12:00:00`));

export const nameOf = (ref) => {
  const [ns, name] = ref.slice(ref.indexOf(":") + 1).split("/");
  return ns === "default" ? name : `${ns}/${name}`;
};

export function badge(state) {
  const [word, cls] = STATES[state] ?? [state, ""];
  return el("span", { class: `k-badge ${cls}` }, word);
}

export const percent = (n) => new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: n < 0.01 ? 2 : n < 0.1 ? 1 : 0 }).format(n);

// due says until when it is to be fixed.
export function due(p) {
  if (!p.due) return "";
  const left = p.daysLeft;
  if (left == null) return `Fix by ${dayText(p.due)}`;
  if (left < 0) return `${count(-left, "day", "days")} late`;
  return left === 0 ? "Fix today" : `Fix by ${dayText(p.due)}`;
}

// place is what a problem is in.
export function place(p) {
  if (p.package) return [p.package.name, p.package.version].filter(Boolean).join(" ");
  return p.path ? p.path + (p.line ? `:${p.line}` : "") : "";
}

// fix is what to do about one problem.
export function fix(p) {
  if (p.kind === "secret") return "Replace the secret where it is used, then remove it from the code. Its old value stays in the history, so removing it alone isn't enough.";
  if (!p.package) return "Change the code.";
  const to = p.package.fixedIn;
  if (to.length) return `Update ${p.package.name} to ${to.join(" or ")}.${p.package.system ? " A newer base image often has it." : ""}`;
  return { available: `Update ${p.package.name}.`, wontFix: "Its maintainers won't fix it. Remove the package, or accept the risk." }[p.package.fix] ?? "No version with a fix is known yet.";
}

const WHERE = { production: "It runs in production.", running: "It runs, but not in production.", notDeployed: "It isn't deployed yet." };

// why says what makes it as urgent as it is.
export function why(p) {
  const out = [];
  if (p.exploited) out.push(`Attackers use it, known since ${dayText(p.exploited.since)}.`);
  else if (p.reasons.includes("exploited")) out.push("Attackers used it until lately, by the public list.");
  if (p.kind === "secret") out.push("A secret in the code can be used by everyone who can read it.");
  if (p.reasons.includes("likely")) out.push(`Likely to be attacked: ${percent(p.likely)} within 30 days.`);
  if (["critical", "high"].includes(p.severity)) out.push(`${capital(p.severity)} severity.`);
  if (p.kind !== "secret") out.push(WHERE[p.where] ?? "");
  return out.filter(Boolean).join(" ");
}

const row = (term, ...value) => [el("dt", {}, term), el("dd", {}, ...value)];

const outside = (href, text) => el("a", { href, target: "_blank", rel: "noopener noreferrer" }, text);

// method is a score's, as people write it: CVSS 3.1.
const method = (m) => m.replace(/^CVSSv(\d)(\d)?$/, (_, a, b) => `CVSS ${a}${b ? `.${b}` : ""}`);

function attacked({ since, due: by }) {
  const past = by && new Date(`${by}T23:59:59`) < new Date();
  return `Since ${dayText(since)}, by CISA's list${by ? `. US agencies ${past ? "had" : "have"} until ${dayText(by)} to fix it` : ""}`;
}

// facts are what is known of a problem itself.
export function facts(p) {
  return el("dl", {},
    ...row("Severity", p.tools.length ? p.tools.map((t) => `${capital(t.severity)} by ${t.name}`).join(", ") : capital(p.severity)),
    ...(p.scores.length ? row("Score", p.scores.map((s) => `${method(s.method)}: ${s.score}${s.source ? ` by ${s.source}` : ""}`).join(", ")) : []),
    ...(p.likely ? row("Chance of an attack", `${percent(p.likely)} within 30 days, by FIRST's EPSS`) : []),
    ...(p.exploited ? row("Attacked", attacked(p.exploited)) : []),
    ...(p.aliases.length ? row("Also called", p.aliases.join(", ")) : []),
    ...(p.url ? row("Read more", outside(p.url, new URL(p.url).host)) : []));
}

// about is its title and description, once when one begins with the other.
export function about(p) {
  const title = p.title && p.title !== p.id && !p.description?.startsWith(p.title.replace(/(…|\.\.\.)$/, "")) ? el("p", {}, el("strong", {}, p.title)) : null;
  return [title, p.description ? el("p", {}, p.description) : null];
}

// decided says who decided that it needs no fix.
export function decided(p) {
  const d = p.decided;
  if (!d) return null;
  if (d.ref) return el("p", { class: "k-banner k-tone-info" }, "Decided by ", el("a", { href: `/catalog/${d.ref.split(":")[0]}/${d.ref.split(":")[1]}` }, nameOf(d.ref)), ", so it doesn't count.");
  return el("p", { class: "k-banner k-tone-info" }, `${IN_TOOL[d.state] ?? "Decided"} in ${p.tools.map((t) => t.name).join(", ")}${d.by ? ` by ${d.by}` : ""}, so it doesn't count.${d.reason ? ` ${d.reason}` : ""}`);
}

// problem is one with all there is to know, folded.
export function problem(p, { accept, base = "" } = {}) {
  const e = p.environments ?? [];
  return el("li", { "data-keep": p.key }, el("details", {},
    el("summary", {}, badge(p.level), " ", el("strong", {}, p.id), " ", place(p), " ",
      el("span", { class: p.daysLeft < 0 ? "k-badge k-tone-danger" : "k-meta" }, p.decided ? "" : due(p))),
    decided(p),
    ...about(p),
    el("p", {}, el("strong", {}, "What to do: "), fix(p)),
    el("p", {}, el("strong", {}, `Why ${(STATES[p.level]?.[0] ?? "").toLowerCase()}: `), why(p)),
    el("p", { class: "k-meta" }, joined(KINDS[p.kind], `Known here since ${dayText(p.knownSince)}`, e.length ? `In ${e.join(", ")}` : "")),
    facts(p),
    el("p", { class: "k-toolbar k-small" }, el("a", { href: `${base}/?problem=${encodeURIComponent(p.id)}` }, "Who else has it"), accept && !p.decided ? el("a", { href: accept(p) }, "Accept risk") : null)));
}
