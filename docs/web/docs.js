// The Docs page's filters apply as soon as one is picked.

for (const select of document.querySelectorAll(".doc-filters select")) {
  select.addEventListener("change", () => select.form.requestSubmit());
}
