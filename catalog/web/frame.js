// Runs inside the sandboxed frame of an entity extension (see
// extensions.js). It asks the page for the extension, imports its module,
// creates its element with a kigumi context bridged to the page, and keeps
// the frame as tall as its content.

// The frame has an opaque origin, where Web Storage throws. Libraries that
// expect it get a store that lasts as long as the frame.
function memoryStorage() {
  const m = new Map();
  return {
    get length() {
      return m.size;
    },
    key: (i) => [...m.keys()][i] ?? null,
    getItem: (k) => (m.has(String(k)) ? m.get(String(k)) : null),
    setItem: (k, v) => void m.set(String(k), String(v)),
    removeItem: (k) => void m.delete(String(k)),
    clear: () => m.clear(),
  };
}
for (const name of ["localStorage", "sessionStorage"]) {
  try {
    void window[name];
  } catch {
    try {
      Object.defineProperty(window, name, { value: memoryStorage(), configurable: true });
    } catch {
      // Left as it is: the library has to cope.
    }
  }
}

// entityPath is the page of the entity ref, or of one of its extension tabs
// ("<plugin>/<id>"), as in extensions.js.
function entityPath(catalogPath, ref, extension) {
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

let started = false;

function start(init, port) {
  const pending = new Map();
  let nextID = 0;
  let el;

  const call = (request) =>
    new Promise((resolve, reject) => {
      const id = ++nextID;
      pending.set(id, { resolve, reject });
      port.postMessage({ type: "fetch", id, request });
    });

  const context = {
    ...init.context,
    async fetch(path, opts = {}) {
      const headers = {};
      new Headers(opts.headers ?? {}).forEach((v, k) => (headers[k] = v));
      const a = await call({ path, method: opts.method ?? "GET", headers, body: opts.body ?? null });
      const noBody = [101, 204, 205, 304].includes(a.status);
      return new Response(noBody ? null : a.body, { status: a.status, statusText: a.statusText, headers: a.headers });
    },
    navigate(path) {
      port.postMessage({ type: "navigate", path });
    },
    entityPath(ref, extension) {
      return entityPath(init.context.catalogPath, ref, extension);
    },
  };

  port.onmessage = ({ data: m }) => {
    if (m?.type === "fetch") {
      const p = pending.get(m.id);
      if (!p) return;
      pending.delete(m.id);
      m.error ? p.reject(new TypeError(m.error)) : p.resolve(m.answer);
    } else if (m?.type === "theme") {
      document.documentElement.dataset.theme = m.theme;
      context.theme = m.theme;
      el?.dispatchEvent(new CustomEvent("kigumi:theme", { detail: { theme: m.theme } }));
    }
  };

  document.documentElement.dataset.theme = context.theme;
  let queued = false;
  new ResizeObserver(() => {
    if (queued) return;
    queued = true;
    requestAnimationFrame(() => {
      queued = false;
      // scrollHeight is rounded down, which leaves a fraction of a pixel
      // to scroll; the box's own height is not.
      const height = Math.ceil(document.documentElement.getBoundingClientRect().height);
      port.postMessage({ type: "resize", height });
    });
  }).observe(document.body);

  (async () => {
    await import(init.module);
    await customElements.whenDefined(init.element);
    el = document.createElement(init.element);
    el.kigumi = context;
    document.body.append(el);
    port.postMessage({ type: "mounted" });
  })().catch((err) => port.postMessage({ type: "error", message: String(err?.message ?? err) }));
}

addEventListener("message", (e) => {
  if (started || e.source !== parent || e.data?.type !== "kigumi:init" || !e.ports[0]) return;
  started = true;
  start(e.data, e.ports[0]);
});
parent.postMessage({ type: "kigumi:ready" }, "*");
