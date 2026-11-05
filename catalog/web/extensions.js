// Mounts the entity extensions on the page: tabs and cards that other plugins
// add (catalog-entity-ui.v1). Each runs in the isolation mode the catalog
// put on its place, with a kigumi context (entity, fetch to its plugin's API,
// navigate, theme, viewport):
//
// - native (ext/native.js): in the page, for plugins the operator trusts;
// - remote (ext/remote.js): sandboxed, drawn by the page as its own;
// - frame (ext/frame.js): sandboxed, in a frame of its own.
//
// Each is mounted on its own, so one that fails leaves a note in its place
// only.

const modes = {
  native: () => import("./ext/native.js"),
  remote: () => import("./ext/remote.js"),
  frame: () => import("./ext/frame.js"),
};

function failed(slot, err) {
  console.error(`entity extension ${slot.dataset.plugin}/${slot.dataset.element}:`, err);
  const note = document.createElement("p");
  note.className = "ext-failed";
  note.textContent = "This extension could not be loaded.";
  slot.replaceChildren(note);
}

const dataEl = document.getElementById("k-entity");
const data = {
  entity: dataEl ? JSON.parse(dataEl.textContent) : null,
  entityRef: dataEl?.dataset.ref ?? "",
  catalogPath: dataEl?.dataset.catalog ?? "",
};

for (const slot of document.querySelectorAll("[data-k-ext]")) {
  const d = slot.dataset;
  const ctxData = { ...data, plugin: d.plugin, basePath: d.base, apiBase: d.api };
  (modes[d.isolation] ?? modes.frame)()
    .then((m) => m.mount(slot, d, ctxData))
    .catch((err) => failed(slot, err));
}
