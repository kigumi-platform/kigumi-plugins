// Tabs that fit their row (kit.css .k-tabs): the tabs past the row's
// width move, in order, into a More menu at its end, as the page narrows,
// and come back as it widens. The current tab (aria-current) always stays
// in the row. The links themselves move, so their badges and listeners go
// with them. Without this script the row scrolls sideways instead.

const fitted = new WeakSet();

// fitTabs fits every nav.k-tabs under root now and each added later.
export function fitTabs(root = document) {
  for (const nav of root.querySelectorAll("nav.k-tabs")) fit(nav);
  if (root !== document || typeof MutationObserver === "undefined") return;
  new MutationObserver((records) => {
    for (const r of records) {
      for (const n of r.addedNodes) {
        if (!(n instanceof Element)) continue;
        if (n.matches("nav.k-tabs")) fit(n);
        for (const nav of n.querySelectorAll("nav.k-tabs")) fit(nav);
      }
    }
  }).observe(document.body, { childList: true, subtree: true });
}

function fit(nav) {
  if (fitted.has(nav) || typeof ResizeObserver === "undefined") return;
  fitted.add(nav);
  const doc = nav.ownerDocument;
  const more = doc.createElement("details");
  more.className = "k-menu k-tabs-more";
  const summary = doc.createElement("summary");
  summary.setAttribute("aria-haspopup", "menu");
  summary.textContent = "More";
  const panel = doc.createElement("div");
  more.append(summary, panel);
  nav.classList.add("k-tabs-fit");
  nav.append(more);
  // The links in the page's order, which the row and the menu share; one
  // added later goes at the end.
  const order = [...nav.querySelectorAll(":scope > a")];
  const links = () => {
    for (const a of nav.querySelectorAll(":scope > a")) if (!order.includes(a)) order.push(a);
    return order.filter((a) => a.parentElement === nav || a.parentElement === panel);
  };
  let width = -1;
  const layout = (force) => {
    if (!force && nav.clientWidth === width) return;
    width = nav.clientWidth;
    // A link that moves loses the keyboard's focus.
    const focused = nav.contains(doc.activeElement) ? doc.activeElement : null;
    place();
    if (focused && doc.activeElement !== focused) (panel.contains(focused) ? summary : focused).focus({ preventScroll: true });
  };
  const place = () => {
    more.open = false;
    const all = links();
    for (const a of all) nav.insertBefore(a, more);
    more.hidden = true;
    if (nav.scrollWidth <= nav.clientWidth) return;
    more.hidden = false;
    // Move the last tabs, never the current one, until the row fits.
    const moved = [];
    for (let i = all.length - 1; i >= 0 && nav.scrollWidth > nav.clientWidth; i--) {
      const a = all[i];
      if (a.getAttribute("aria-current") === "page") continue;
      moved.unshift(a);
      panel.prepend(a);
    }
    summary.title = `${moved.length} more tabs`;
    more.hidden = moved.length === 0;
    more.classList.toggle("k-tabs-more-badged", moved.some((a) => a.querySelector("[data-k-badge]")));
  };
  new ResizeObserver(() => layout()).observe(nav);
  // A badge put on a tab changes its width: fit again. Moving tabs, which
  // changes only the row's and the menu's children, does not.
  new MutationObserver((records) => {
    if (records.some((r) => r.target !== nav && r.target !== panel)) layout(true);
  }).observe(nav, { childList: true, subtree: true });
  // So does the page's font, which can arrive after the first paint.
  doc.fonts?.addEventListener("loadingdone", () => layout(true));
  layout();
}
