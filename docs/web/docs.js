// The Docs page's filters apply as soon as one is picked.

for (const select of document.querySelectorAll(".doc-filters select")) {
  select.addEventListener("change", () => select.form.requestSubmit());
}

// Code has a copy button in its corner; the shell copies, and shows it did.
for (const pre of document.querySelectorAll(".doc-content pre")) {
  const box = document.createElement("div");
  box.className = "doc-copy-box";
  pre.replaceWith(box);
  const copy = document.createElement("button");
  copy.type = "button";
  copy.className = "secondary k-small doc-copy";
  copy.title = "Copy";
  copy.setAttribute("aria-label", pre.closest(".doc-diagram") ? "Copy source" : "Copy code");
  copy.dataset.kCopyText = pre.textContent.replace(/\n$/, "");
  copy.innerHTML = '<svg aria-hidden="true" width="16" height="16"><use href="/_kigumi/ui/icons.svg#i-copy"/></svg>';
  box.append(pre, copy);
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
