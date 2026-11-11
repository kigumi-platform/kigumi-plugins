// The login chooser: one link per sign-in method from /_kigumi/me. Static
// (its hash is in the page's CSP); the page's data comes from location and
// /_kigumi/me, never from the server-side template.

// Same-site absolute paths only, as in shell.js: no scheme, no "//host" or
// "/\host", and no ASCII control characters anywhere.
const isPath = (p) => typeof p === "string" && /^\/(?![\/\\\x00-\x20])/.test(p) && !/[\x00-\x1f\x7f]/.test(p);

const params = new URLSearchParams(location.search);
const next = isPath(params.get("next")) ? params.get("next") : "/";
const withNext = (href) => href + (href.includes("?") ? "&" : "?") + "next=" + encodeURIComponent(next);

// A sprite icon by name, a key for a provider that names none.
const icon = (name) => {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  const use = document.createElementNS(svg.namespaceURI, "use");
  use.setAttribute("href", `/_kigumi/ui/icons.svg#i-${/^[a-z-]+$/.test(name ?? "") ? name : "key"}`);
  svg.append(use);
  return svg;
};

const shell = document.querySelector("kigumi-shell");
const status = document.getElementById("status");
const list = document.getElementById("logins");
const say = (text) => {
  status.textContent = text;
  status.hidden = false;
};
// The card is hidden (aria-busy) until there is something to choose, so it
// appears whole; it stays hidden while a redirect is on its way.
const ready = () => shell.removeAttribute("aria-busy");

let me = null;
try {
  const res = await fetch("/_kigumi/me", { credentials: "same-origin", headers: { Accept: "application/json" } });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  me = await res.json();
} catch {
  me = null;
}

if (!me || typeof me !== "object") {
  ready();
  say("Sign-in is unavailable right now. ");
  const retry = document.createElement("a");
  retry.href = location.pathname + location.search;
  retry.textContent = "Try again";
  status.append(retry);
} else {
  const user = me.user && typeof me.user === "object" ? me.user : null;
  const logins = (Array.isArray(me.logins) ? me.logins : [])
    .filter((l) => l && isPath(l.href) && typeof l.label === "string" && l.label !== "");
  if (user && !user.guest) {
    // Already signed in: nothing to choose.
    location.replace(next);
  } else if (logins.length === 1) {
    location.replace(withNext(logins[0].href));
  } else if (logins.length === 0) {
    ready();
    say("No sign-in methods are configured.");
  } else {
    // The first way in stands out; guest access comes last, set apart.
    const members = logins.filter((l) => !l.anonymous);
    const guests = logins.filter((l) => l.anonymous);
    const add = (l, kind) => {
      const a = document.createElement("a");
      a.className = `login ${kind}`.trim();
      a.href = withNext(l.href);
      a.append(icon(l.icon), l.label);
      const li = document.createElement("li");
      li.append(a);
      list.append(li);
    };
    members.forEach((l, i) => add(l, i === 0 ? "first" : ""));
    if (members.length && guests.length) {
      const or = document.createElement("li");
      or.className = "or";
      or.textContent = "or";
      list.append(or);
    }
    guests.forEach((l) => add(l, members.length ? "guest" : ""));
    list.hidden = false;
    ready();
  }
}
