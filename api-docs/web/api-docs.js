// Renders the documents core lists at /_kigumi/apis with Scalar: core's own,
// the plugins' (requests go to /api<mount> with the user's session) and the
// capability contracts (read-only: browsers cannot call them).
const status = document.getElementById("api-docs-status");

const darkQuery = matchMedia("(prefers-color-scheme: dark)");

// dark follows the shell: an explicit data-theme on <html>, else the system.
function dark() {
  const t = document.documentElement.dataset.theme;
  return t ? t === "dark" : darkQuery.matches;
}

function title(d) {
  if (d.group === "capability") return `Capability: ${d.title}`;
  if (d.group === "plugin") return `Plugin: ${d.title}`;
  return d.title;
}

function slug(d) {
  return d.name === "kigumi" ? "core" : `${d.group}-${d.name}`.replace(/[^a-z0-9-]/gi, "-");
}

// Browsers cannot call the capability contracts or the plugin protocol, which
// need a plugin token.
function readOnly(d) {
  return d.group === "capability" || (d.group === "core" && d.name !== "kigumi");
}

// common turns off everything that would reach another site, and leaves the
// look to the shell's tokens (api-docs.css).
function common() {
  return {
    theme: "none",
    withDefaultFonts: false,
    telemetry: false,
    agent: { disabled: true },
    showDeveloperTools: "never",
    hideDarkModeToggle: true,
    forceDarkModeState: dark() ? "dark" : "light",
    persistAuth: false,
  };
}

async function main() {
  let items;
  try {
    const r = await fetch("/_kigumi/apis", { headers: { Accept: "application/json" } });
    if (!r.ok) throw new Error(`HTTP ${r.status}`);
    items = (await r.json()).items ?? [];
  } catch (e) {
    status.textContent = `The API documents could not be loaded (${e.message}). Try again shortly.`;
    return;
  }
  const configs = items.map((d, i) => ({
    ...common(),
    title: title(d),
    slug: slug(d),
    url: d.spec,
    default: i === 0,
    ...(d.base ? { servers: [{ url: location.origin + d.base }] } : {}),
    ...(readOnly(d) ? { hideTestRequestButton: true } : {}),
  }));
  status.remove();
  window.Scalar.createApiReference("#api-docs", configs);

  // Follow the shell's theme switch by swapping Scalar's mode class.
  // updateConfiguration would replace the whole configuration, turning the
  // assistant and developer tools back on.
  const sync = () => {
    const d = dark();
    document.body.classList.toggle("dark-mode", d);
    document.body.classList.toggle("light-mode", !d);
  };
  new MutationObserver(sync).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  darkQuery.addEventListener("change", sync);
}

main();
