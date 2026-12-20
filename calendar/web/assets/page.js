// The plugin's page: the calendar, at the plugin's mount.

import { calendarView } from "./view.js";
import { timeZone, unwall, wall } from "/_kigumi/ui/time.js";

await customElements.whenDefined("kigumi-shell");

// The page is under the mount the scripts were loaded from; the API is
// under /api and the same mount.
const PREFIX = new URL(".", import.meta.url).pathname.replace(/\/assets\/$/, "");

// keymap listens for single keys on the page, left alone while the viewer
// types in a field or holds a modifier.
const keymap = {
  set(key, f) {
    addEventListener("keydown", (e) => {
      if (e.key !== key || e.ctrlKey || e.metaKey || e.altKey || e.defaultPrevented) return;
      if (e.target.closest?.("input, textarea, select, [contenteditable]") || document.querySelector("dialog[open]")) return;
      e.preventDefault();
      f(e);
    });
  },
};

calendarView(document.getElementById("calendar"), {
  fetch: (path, init) => fetch(`/api${PREFIX}${path}`, init),
  entityPath: (ref) => {
    const [kind, rest] = ref.split(":");
    return `/catalog/${kind}/${rest}`;
  },
  keymap,
  clock: { wall: (d) => wall(d), unwall: (w) => unwall(w), zone: timeZone },
});
