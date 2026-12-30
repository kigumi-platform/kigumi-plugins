// The kit's bar of what makes up a whole, and what is pointed at in it:
//
//   import { shareBar, standOut } from "/_kigumi/ui/bar.js";
//   box.append(shareBar([
//     { at: "gold", word: "Gold", count: 3, cls: "k-color-gold", pick: () => show("gold") },
//   ], { large: true }));
//   standOut(page);
//
// It draws plain markup with kit classes (.k-bar). A part with a pick can be
// clicked. Links in a .k-counts beside it do the same for the keyboard.

// shareBar has a part for each of parts that has a count. at names the part
// for standOut.
export function shareBar(parts, { large = false } = {}) {
  const shown = parts.filter((p) => p.count > 0);
  const all = shown.reduce((n, p) => n + p.count, 0);
  const bar = document.createElement("div");
  bar.className = large ? "k-bar k-bar-large" : "k-bar";
  bar.setAttribute("role", "img");
  bar.setAttribute("aria-label", shown.map((p) => `${p.word}: ${p.count.toLocaleString("en")}`).join(", "));
  for (const p of shown) {
    const part = document.createElement("span");
    part.className = `k-tip ${p.cls}`;
    part.dataset.at = p.at;
    part.dataset.tip = `${p.word}: ${p.count.toLocaleString("en")} of ${all.toLocaleString("en")} (${Math.round((p.count / all) * 100)}%)`;
    part.style.flex = `${p.count} 0 0`;
    if (p.pick) {
      part.classList.add("k-pick");
      part.addEventListener("click", p.pick);
    }
    bar.append(part);
  }
  return bar;
}

// standOut fades the others while one with data-at is pointed at: from a
// .k-counts, in every bar under root; from a part of a bar, in that bar and in
// the .k-counts.
export function standOut(root) {
  const show = (e) => {
    const at = e.type === "pointerleave" || e.type === "focusout" ? null : e.target.closest?.("[data-at]");
    for (const old of root.querySelectorAll(".k-out, .k-on")) old.classList.remove("k-out", "k-on");
    if (!at) return;
    const own = at.closest(".k-bar");
    for (const group of own ? [own, root.querySelector(".k-counts")] : root.querySelectorAll(".k-bar, .k-counts")) {
      group?.classList.add("k-out");
      group?.querySelector(`[data-at="${CSS.escape(at.dataset.at)}"]`)?.classList.add("k-on");
    }
  };
  for (const type of ["pointerover", "pointerleave", "focusin", "focusout"]) root.addEventListener(type, show);
}
