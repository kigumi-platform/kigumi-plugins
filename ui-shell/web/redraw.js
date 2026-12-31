// Drawing a page again without losing the person's place:
//
//   import { redraw } from "/_kigumi/ui/redraw.js";
//   redraw(page, filters(d), summary(d), list(d));
//
// It is replaceChildren that keeps where the page is scrolled to, also when
// it gets shorter, and what has the keyboard's focus: the same element when
// it is drawn again, else the new one with the same data-keep, id or
// aria-label. A tab chosen in a row's More menu has it once it is in the row.

// findOf is a selector for what is e once it is drawn again.
function findOf(e) {
  const key = ["data-keep", "id", "aria-label"].find((k) => e.getAttribute(k));
  if (key) return `[${key}="${CSS.escape(e.getAttribute(key))}"]`;
  const row = e.closest(".k-tabs-more") && e.closest("nav[aria-label]");
  return row ? `nav[aria-label="${CSS.escape(row.getAttribute("aria-label"))}"] [aria-current="page"]` : "";
}
const inView = (r) => r.bottom > 0 && r.top < innerHeight;

const held = new WeakSet(); // the roots whose height hold keeps

// hold keeps root tall enough for the page to stay scrolled to y, with
// below of the page under root. The room it adds is out of sight, and goes
// as the person scrolls up.
function hold(root, y, below) {
  const need = y + innerHeight - below - (root.getBoundingClientRect().top + scrollY);
  root.style.minHeight = y > 0 && need > 0 ? `${Math.ceil(need)}px` : "";
}

/** Replaces what is in root with parts, and keeps the person's place. */
export function redraw(root, ...parts) {
  const y = scrollY;
  const below = document.documentElement.scrollHeight - (root.getBoundingClientRect().bottom + y);
  const focused = root.contains(document.activeElement) ? document.activeElement : null;
  const find = focused && findOf(focused);
  const was = focused?.getBoundingClientRect();

  if (y > 0) hold(root, y, below);
  root.replaceChildren(...parts);

  // A picker opens when it gets the focus, so it is left alone.
  const again = !focused || focused.closest("kigumi-picker") ? null
    : focused.isConnected ? focused : find ? root.querySelector(find) : null;
  again?.focus({ preventScroll: true });
  // What was used stays under the pointer when something above it changed.
  const moved = again && inView(was) ? again.getBoundingClientRect().top + scrollY - (was.top + y) : 0;
  const to = Math.max(0, y + moved);
  hold(root, to, below);
  if (Math.abs(scrollY - to) >= 1) scrollTo({ top: to, behavior: "instant" });

  if (!root.style.minHeight || held.has(root)) return;
  held.add(root);
  addEventListener("scroll", function less() {
    const had = parseFloat(root.style.minHeight) || 0;
    hold(root, scrollY, below);
    // Only ever less: scrolling down adds no room.
    if ((parseFloat(root.style.minHeight) || 0) > had) root.style.minHeight = `${had}px`;
    if (root.style.minHeight) return;
    held.delete(root);
    removeEventListener("scroll", less);
  }, { passive: true });
}
