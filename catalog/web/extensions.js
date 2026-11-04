// Loads the script modules of the entity extensions on the page (tabs and
// cards that other plugins add, see catalog-entity-ui.v1). Each module is
// imported on its own, so one that fails to load only leaves a note in its
// own place and the others still work.
const failed = (el) => {
  const note = document.createElement("p");
  note.className = "ext-failed";
  note.textContent = "This extension could not be loaded.";
  el.replaceChildren(note);
};

const byModule = new Map();
for (const el of document.querySelectorAll("[data-k-module]")) {
  const url = el.dataset.kModule;
  if (!byModule.has(url)) byModule.set(url, []);
  byModule.get(url).push(el);
}

for (const [url, els] of byModule) {
  import(url).catch((err) => {
    console.error(`entity extension ${url}:`, err);
    els.forEach(failed);
  });
}
