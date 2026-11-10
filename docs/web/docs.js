// The Docs page's filters apply as soon as one is picked.

for (const select of document.querySelectorAll(".doc-filters select")) {
  select.addEventListener("change", () => select.form.requestSubmit());
}

// Diagrams load Mermaid, so only pages that have one do.
const figures = [...document.querySelectorAll(".doc-content figure.doc-diagram[data-diagram=mermaid]")];
if (figures.length) import("./diagrams.js").then((m) => m.drawAll(figures));
