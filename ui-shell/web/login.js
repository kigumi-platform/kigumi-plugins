// The login chooser: one link per sign-in method from /_kigumi/me. Static
// (its hash is in the page's CSP); the page's data comes from location and
// /_kigumi/me, never from the server-side template.

// Same-site absolute paths only, as in shell.js: no scheme, no "//host" or
// "/\host", and no ASCII control characters anywhere.
const isPath = (p) => typeof p === "string" && /^\/(?![\/\\\x00-\x20])/.test(p) && !/[\x00-\x1f\x7f]/.test(p);

const params = new URLSearchParams(location.search);
const next = isPath(params.get("next")) ? params.get("next") : "/";
const withNext = (href) => href + (href.includes("?") ? "&" : "?") + "next=" + encodeURIComponent(next);

const status = document.getElementById("status");
const list = document.getElementById("logins");
const say = (text) => {
  status.textContent = text;
  status.hidden = false;
};

let me = null;
try {
  const res = await fetch("/_kigumi/me", { credentials: "same-origin", headers: { Accept: "application/json" } });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  me = await res.json();
} catch {
  me = null;
}

if (!me || typeof me !== "object") {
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
    say("No sign-in methods are configured.");
  } else {
    for (const l of logins) {
      const a = document.createElement("a");
      a.className = "login";
      a.href = withNext(l.href);
      a.textContent = l.label;
      const li = document.createElement("li");
      li.append(a);
      list.append(li);
    }
    list.hidden = false;
    list.querySelector("a").focus();
  }
}
