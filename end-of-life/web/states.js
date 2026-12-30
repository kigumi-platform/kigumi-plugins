// How long software is supported, in words: for the page and the card.

import { formatDate } from "/_kigumi/ui/time.js";

export const STATES = {
  ended: ["Out of support", "k-tone-danger"],
  endingSoon: ["Ending soon", "k-tone-warning"],
  unknown: ["Not known", "k-color-gray"],
  securityOnly: ["Security fixes only", "k-tone-info"],
  supported: ["Supported", "k-tone-ok"],
  noEndAnnounced: ["No end announced", "k-color-teal"],
};

export function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  e.append(...children.filter((c) => c != null && c !== ""));
  return e;
}

export const number = (n) => new Intl.NumberFormat().format(n);
export const count = (n, one, many) => `${number(n)} ${n === 1 ? one : many}`;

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

// title is software with its version, the whole one or its release.
export const title = (i, whole = false) => [i.title, (whole ? i.version : "") || i.release || i.version].filter(Boolean).join(" ");

// span is a number of days as people say it.
function span(days) {
  return days < 730 ? count(days, "day", "days") : `${number(Math.floor(days / 365.25))} years`;
}

// left is how long it is supported, without the date.
export function left(i) {
  const d = i.days;
  if (d == null) return i.state === "ended" ? "Ended" : i.state === "unknown" ? "No date for this version" : "";
  if (d < 0) return `${span(-d)} ago`;
  return d === 0 ? "Today" : `In ${span(d)}`;
}

// when is the same as a sentence, with the date.
export function when(i) {
  if (i.state === "unknown") return "No support date for this version";
  if (!i.until) return i.state === "ended" ? "Support has ended" : "No end of support announced";
  if (i.days < 0) return `Support ended on ${dayText(i.until)}, ${left(i).toLowerCase()}`;
  return `Supported until ${dayText(i.until)}${i.days <= 365 ? `, ${i.days === 0 ? "today" : `${count(i.days, "day", "days")} left`}` : ""}`;
}

// company says whose date counts, when it is the company's own.
export function company(i) {
  if (!i.company) return null;
  const vendor = i.vendorUntil ? `${i.vendorEnded ? "Its vendor's support ended" : "Its vendor supports it until"} ${i.vendorEnded ? "on " : ""}${dayText(i.vendorUntil)}.` : i.vendorEnded ? "Its vendor's support has ended." : "";
  return el("span", { class: "k-meta" }, `Your company's date: ${i.company.reason} ${vendor}`.trim(), i.company.link ? " " : "",
    i.company.link ? el("a", { href: i.company.link, target: "_blank", rel: "noopener noreferrer" }, "Read more") : "");
}
