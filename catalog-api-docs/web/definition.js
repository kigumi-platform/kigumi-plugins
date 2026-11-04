// The Definition tab of catalog API entities (catalog-entity-ui.v1): the
// catalog puts <catalog-api-docs-definition> in the page, and the element
// reads the entity from catalog.v1 and renders spec.definition with Scalar.
// The definition is written by whoever can edit the catalog, so nothing in
// it is trusted: requests from the page are off (no "Test Request"), the
// catalog page's CSP allows scripts from the site only and Scalar sanitises
// the Markdown it renders.

const TAG = "catalog-api-docs-definition";
const darkQuery = matchMedia("(prefers-color-scheme: dark)");

// dark follows the shell: an explicit data-theme on <html>, else the system.
const dark = () => {
  const t = document.documentElement.dataset.theme;
  return t ? t === "dark" : darkQuery.matches;
};

// Scalar's standalone build only comes as a classic script that sets
// window.Scalar. It is loaded once and the global put back as it was, so
// the page keeps no global from this plugin.
let scalar;
function loadScalar(base) {
  scalar ??= new Promise((resolve, reject) => {
    const had = Object.hasOwn(window, "Scalar");
    const before = window.Scalar;
    const script = document.createElement("script");
    script.src = `${base}/assets/scalar/standalone.js`;
    script.onload = () => {
      const api = window.Scalar;
      if (had) window.Scalar = before;
      else delete window.Scalar;
      api ? resolve(api) : reject(new Error("Scalar did not load"));
    };
    script.onerror = () => reject(new Error("Scalar did not load"));
    document.head.append(script);
  });
  return scalar;
}

function addStyles(base) {
  const href = `${base}/assets/definition.css`;
  if (document.querySelector(`link[rel="stylesheet"][href="${CSS.escape(href)}"]`)) return;
  const link = document.createElement("link");
  link.rel = "stylesheet";
  link.href = href;
  document.head.append(link);
}

// Scalar picks light or dark from a class on <body>.
function syncTheme() {
  const d = dark();
  document.body.classList.toggle("dark-mode", d);
  document.body.classList.toggle("light-mode", !d);
}

class Definition extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started) return;
    this.#started = true;
    this.#render().catch((err) => {
      console.error(`${TAG}:`, err);
      this.#note(`The definition could not be shown (${err.message}).`);
    });
  }

  #note(text) {
    const p = document.createElement("p");
    p.className = "k-muted";
    p.textContent = text;
    this.replaceChildren(p);
  }

  async #render() {
    const base = this.getAttribute("base-path") ?? "";
    const m = /^([^:/]+):([^:/]+)\/([^:/]+)$/.exec(this.getAttribute("entity-ref") ?? "");
    if (!m) throw new Error("no entity");
    addStyles(base);
    this.#note("Loading the definition…");

    const path = m.slice(1).map(encodeURIComponent).join("/");
    const r = await fetch(`/api/_cap/catalog.v1/entities/${path}`, { headers: { Accept: "application/json" } });
    if (!r.ok) throw new Error(`catalog answered ${r.status}`);
    let definition = (await r.json())?.spec?.definition;
    if (definition && typeof definition === "object") definition = JSON.stringify(definition);
    if (typeof definition !== "string" || definition.trim() === "") {
      this.#note("This API has no definition (spec.definition).");
      return;
    }

    const Scalar = await loadScalar(base);
    const mount = document.createElement("div");
    this.replaceChildren(mount);
    syncTheme();
    Scalar.createApiReference(mount, {
      content: definition,
      theme: "none",
      withDefaultFonts: false,
      telemetry: false,
      agent: { disabled: true },
      showDeveloperTools: "never",
      hideDarkModeToggle: true,
      forceDarkModeState: dark() ? "dark" : "light",
      persistAuth: false,
      hideTestRequestButton: true,
    });
  }
}

if (!customElements.get(TAG)) {
  customElements.define(TAG, Definition);
  // Follow the shell's theme switch. Scalar's updateConfiguration would
  // replace the whole configuration, so only the mode class is swapped.
  new MutationObserver(syncTheme).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  darkQuery.addEventListener("change", syncTheme);
}
