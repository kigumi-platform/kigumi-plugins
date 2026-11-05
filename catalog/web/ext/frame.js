// The frame mode: the element runs in a sandboxed frame shown in its place,
// a box of its own. A tab's frame fills the window below the top bar and
// scrolls its own document; the page scrolls until the frame reaches the
// bar, and the browser hands scrolling between the two. A card's frame is
// as tall as its content, any number per page, and the page scrolls for it.

import { openSandbox } from "./bridge.js";
import { coveredTop, scrollToOffset } from "./shared.js";

const MAX_HEIGHT = 100000;

// fillPage sizes a tab's frame: the window's height below the bar, reaching
// over what follows it (padding) to the page's end, measured with the frame
// that tall so that a page's minimum height does not count.
function fillPage(frame) {
  const size = () => {
    frame.style.height = `${Math.max(200, innerHeight - coveredTop())}px`;
    frame.style.marginBottom = "0px";
    const below = document.documentElement.scrollHeight - (frame.getBoundingClientRect().bottom + scrollY);
    frame.style.marginBottom = `${-Math.max(0, below)}px`;
  };
  size();
  addEventListener("resize", size);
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
        case "pin":
          // The tab went to a fragment: bring all of the frame into view.
          if (fill) scrollTo({ top: document.documentElement.scrollHeight, behavior: "instant" });
          break;
      }
    },
  });
}
