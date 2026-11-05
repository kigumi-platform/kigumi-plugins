// The Definition tab of catalog API entities (catalog-entity-ui.v1): the
// catalog creates <catalog-api-docs-definition>, gives it its kigumi
// context and the element renders the entity's spec.definition with Scalar.
// The definition is written by whoever can edit the catalog, so nothing in
// it is trusted: requests are off (no "Test Request"), scripts run only from
// the site (CSP) and Scalar sanitises the Markdown it renders. In a frame
// (where it runs unless the operator trusts it as native) it cannot reach
// the page at all.

const TAG = "catalog-api-docs-definition";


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

// Scalar picks light or dark from a class on <body>. Scalar's
// updateConfiguration would replace the whole configuration (turning the assistant
// and developer tools back on), so only the class is swapped.
function setTheme(theme) {
  document.body.classList.toggle("dark-mode", theme === "dark");
  document.body.classList.toggle("light-mode", theme !== "dark");
}

class Definition extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.addEventListener("kigumi:theme", (e) => setTheme(e.detail.theme));
    // Scalar opens its search on Ctrl+K (Cmd+K) pressed in its document.
    // The page holds the shortcut, so that it works wherever the focus is
    // and the browser does not take it; it is played to Scalar here.
    this.kigumi.keymap?.set("mod+k", (key) => {
      document.dispatchEvent(new KeyboardEvent("keydown", { ...key, bubbles: true, cancelable: true }));
    });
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
    const { basePath: base, entity, theme, isolation } = this.kigumi;
    addStyles(base);
    // Scalar's sticky parts keep clear of the shell's bar (native), which a
    // frame does not have above it.
    this.style.setProperty("--scalar-custom-header-height", isolation === "frame" ? "0px" : "var(--k-shell-bar, 0px)");
    let definition = entity?.spec?.definition;
    if (definition && typeof definition === "object") definition = JSON.stringify(definition);
    if (typeof definition !== "string" || definition.trim() === "") {
      this.#note("This API has no definition (spec.definition).");
      return;
    }

    const Scalar = await loadScalar(base);
    const mount = document.createElement("div");
    this.replaceChildren(mount);
    setTheme(theme);
    Scalar.createApiReference(mount, {
      content: definition,
      theme: "none",
      withDefaultFonts: false,
      telemetry: false,
      agent: { disabled: true },
      showDeveloperTools: "never",
      hideDarkModeToggle: true,
      forceDarkModeState: theme === "dark" ? "dark" : "light",
      persistAuth: false,
      hideTestRequestButton: true,
      // Its link opens the hosted client at client.scalar.com with this
      // page's address.
      hideClientButton: true,
    });
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, Definition);
