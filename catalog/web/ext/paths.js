// Paths the extension context hands out or accepts, for the page and the
// sandbox alike.

// sitePath accepts a path on this site: absolute, not protocol-relative.
export function sitePath(p) {
  return typeof p === "string" && p.startsWith("/") && !p.startsWith("//") && !p.startsWith("/\\");
}

// apiURL is apiBase + path, refusing anything that could leave the
// plugin's API: dot segments, empty segments, backslashes and their
// percent-encoded forms.
export function apiURL(apiBase, path) {
  if (typeof path !== "string" || !path.startsWith("/")) throw new TypeError("path must start with /");
  const p = path.split(/[?#]/, 1)[0];
  if (/(^|\/)\.\.?(\/|$)|\/\/|\\|%2e|%2f|%5c/i.test(p)) throw new TypeError("path must stay under the plugin's API");
  return apiBase + path;
}

// entityPath is the page of the entity ref, or of one of its extension tabs
// ("<plugin>/<id>").
export function entityPath(catalogPath, ref, extension) {
  const m = /^([^:/]+):([^:/]+)\/([^:/]+)$/.exec(String(ref));
  if (!m) throw new TypeError("not an entity ref");
  const [kind, ns, name] = m.slice(1).map(encodeURIComponent);
  let p = `${catalogPath}/${kind.toLowerCase()}/${ns}/${name}`;
  if (extension != null) {
    const x = /^([a-z0-9-]+)\/([a-z0-9-]+)$/.exec(String(extension));
    if (!x) throw new TypeError("extension must be <plugin>/<id>");
    p += `/-/${x[1]}/${x[2]}`;
  }
  return p;
}
