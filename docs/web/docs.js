// The Docs page's filters apply as soon as one is picked.

for (const select of document.querySelectorAll(".doc-filters select")) {
  select.addEventListener("change", () => select.form.requestSubmit());
}

// Diagrams: Mermaid ones load Mermaid, so only pages that have one do;
// those drawn on the server are images, shown in the page's theme.
const figures = [...document.querySelectorAll(".doc-content figure.doc-diagram")];
if (figures.length) {
  import("./diagrams.js").then((m) => {
    const drawn = figures.filter((f) => f.querySelector(":scope > img"));
    if (drawn.length) m.showImages(drawn);
    const mermaid = figures.filter((f) => f.dataset.diagram === "mermaid" && !f.querySelector(":scope > img"));
    if (mermaid.length) m.drawAll(mermaid);
  });
}
