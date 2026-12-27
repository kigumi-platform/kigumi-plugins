// The login chooser's script. The choices are drawn on the server; a user
// who is signed in already has nothing to choose, and is sent on. Static
// (its hash is in the page's CSP).

// Same-site absolute paths only, as in shell.js: no scheme, no "//host" or
// "/\host", and no ASCII control characters anywhere.
const isPath = (p) => typeof p === "string" && /^\/(?![\/\\\x00-\x20])/.test(p) && !/[\x00-\x1f\x7f]/.test(p);

const params = new URLSearchParams(location.search);
const next = isPath(params.get("next")) ? params.get("next") : "/";

try {
  const res = await fetch("/_kigumi/me", { credentials: "same-origin", headers: { Accept: "application/json" } });
  const me = res.ok ? await res.json() : null;
  const user = me && typeof me.user === "object" ? me.user : null;
  // next passed isPath.
  // nosemgrep: javascript.browser.security.open-redirect.js-open-redirect
  if (user && !user.guest) location.replace(next);
} catch {
  // Stay: the choices are on the page.
}
