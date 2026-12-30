// Mounts the entity extensions on the page: tabs and cards that other plugins
// add (catalog-entity-ui.v1). Each runs in the isolation mode the catalog
// put on its place, with a kigumi context (entity, fetch to its plugin's API,
// navigate, theme, time zone, viewport):
//
// - native (ext/native.js): in the page, for plugins the operator trusts;
// - kit (ext/kit.js): sandboxed, drawn by the page with its UI kit;
// - frame (ext/frame.js): sandboxed, in a frame of its own.
//
// Items they add to the entity's menu open their element in a dialog, in the
// same mode; kit is as frame there.
//
// Each is mounted on its own, so one that fails leaves a note in its place
// only.

import { timeZone } from "/_kigumi/ui/time.js";

import { notifier } from "./ext/notify.js";

const modes = {
  native: () => import("./ext/native.js"),
  kit: () => import("./ext/kit.js"),
  frame: () => import("./ext/frame.js"),
};

function failed(slot, err) {
  console.error(`entity extension ${slot.dataset.plugin}/${slot.dataset.element}:`, err);
  const note = document.createElement("p");
  note.className = "ext-failed";
  note.textContent = `Couldn't load ${slot.dataset.title || "this section"}. Try again in a moment. If it keeps happening, contact an administrator.`;
  slot.replaceChildren(note);
}

const dataEl = document.getElementById("k-entity");
const data = {
  entity: dataEl ? JSON.parse(dataEl.textContent) : null,
  entityRef: dataEl?.dataset.ref ?? "",
  catalogPath: dataEl?.dataset.catalog ?? "",
  // The zone the page shows times in, for an extension in a frame, which
  // keeps no choice of its own.
  timeZone,
};

const dataFor = (d) => ({ ...data, plugin: d.plugin, basePath: d.base, apiBase: d.api });

for (const slot of document.querySelectorAll("[data-k-ext]")) {
  const d = slot.dataset;
  const ctxData = dataFor(d);
  (modes[d.isolation] ?? modes.frame)()
    .then((m) => m.mount(slot, d, ctxData))
    .catch((err) => failed(slot, err));
}

for (const item of document.querySelectorAll("[data-k-menu]")) {
  const d = item.dataset;
  item.addEventListener("click", async () => {
    item.closest("details")?.removeAttribute("open");
    const options = { element: d.element, title: d.title, size: d.size, form: "form" in d };
    try {
      const open = d.isolation === "native" ? (await import("./ext/native.js")).openDirect : (await import("./ext/bridge.js")).openFramedDialog;
      await open(d, dataFor(d), options);
    } catch (err) {
      console.error(`entity extension ${d.plugin}/${d.element}:`, err);
      notifier()(`Couldn't open ${d.title}. Try again in a moment.`, { tone: "danger" });
    }
  });
}
