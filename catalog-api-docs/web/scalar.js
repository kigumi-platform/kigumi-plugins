// Scalar, shared by the Definition and APIs tabs. Definitions are written by
// whoever can edit the catalog, so nothing in them is trusted: requests are
// off (no "Test Request"), scripts run only from the site (CSP) and Scalar
// sanitises the Markdown it renders.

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

export function addStyles(base) {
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
export function setTheme(theme) {
  document.body.classList.toggle("dark-mode", theme === "dark");
  document.body.classList.toggle("light-mode", theme !== "dark");
}

// render draws definition, an OpenAPI document, in mount and resolves to
// Scalar's app.
export async function render(mount, definition, { basePath: base, theme }) {
  const Scalar = await loadScalar(base);
  setTheme(theme);
  return Scalar.createApiReference(mount, {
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

// keymap plays the page's Ctrl+K (Cmd+K) to Scalar, which opens its search
// on it pressed in its document. The page holds the shortcut, so that it
// works wherever the focus is and the browser does not take it.
export function keymap(kigumi) {
  kigumi.keymap?.set("mod+k", (key) => {
    document.dispatchEvent(new KeyboardEvent("keydown", { ...key, bubbles: true, cancelable: true }));
  });
}
