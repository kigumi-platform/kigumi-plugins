// The frame mode: the element runs in a sandboxed frame shown in its place,
// a box of its own. A tab's frame fills the rest of the window below the
// entity's header and tabs and scrolls its own document, the one scrolling
// box on the page, as an app embedded in a portal is. A card's frame is as
// tall as its content, any number per page, and the page scrolls for it.

import { openSandbox } from "./bridge.js";
import { scrollToOffset } from "./shared.js";

const MAX_HEIGHT = 100000;
// Below this a tab's frame stops shrinking and the page scrolls instead.
const MIN_FILL = 320;

// fillPage sizes a tab's frame to the window's height below where it starts,
// reaching over what follows it (padding) to the page's end, so that the
// page does not scroll. It is measured with the page at its top and the
// frame its smallest, so that a page's minimum height does not count.
function fillPage(frame) {
  const size = () => {
    frame.style.height = `${MIN_FILL}px`;
    frame.style.marginBottom = "0px";
    const top = frame.getBoundingClientRect().top + scrollY;
    frame.style.height = `${Math.max(MIN_FILL, Math.floor(innerHeight - top))}px`;
    const below = document.documentElement.scrollHeight - (frame.getBoundingClientRect().bottom + scrollY);
    frame.style.marginBottom = `${-Math.max(0, below)}px`;
  };
  size();
  addEventListener("resize", size);
  // Web fonts can change the height of what is above.
  document.fonts?.ready.then(size);
}

export async function mount(slot, d, data) {
  const frame = document.createElement("iframe");
  frame.className = "ext-frame";
  const fill = d.placement === "tab";
  await openSandbox({
    frame,
    d,
    data,
    layout: fill ? "fill" : "grow",
    viewportBox: frame,
    place: (f) => {
      slot.replaceChildren(f);
      if (fill) fillPage(f);
    },
    onMessage: (m) => {
      switch (m?.type) {
        case "resize": {
          if (fill) break;
          const h = Math.min(Math.max(0, Math.ceil(Number(m.height) || 0)), MAX_HEIGHT);
          frame.style.height = `${h}px`;
          break;
        }
        case "scroll":
          if (!fill) scrollToOffset(frame, Number(m.top), m.smooth);
          break;
      }
    },
  });
}
