// The Calendar tab of catalog entities (catalog-entity-ui.v1): the events
// about the entity, such as the schedules a group owns. The catalog creates
// <calendar-tab> and gives it its kigumi context, the only way the tab
// reaches kigumi. It draws into its own shadow root, with its own styles,
// so it runs the same in a frame and natively.

import { calendarView } from "./view.js";
import { timeZone, unwall, wall } from "/_kigumi/ui/time.js";

const TAG = "calendar-tab";

class CalendarTab extends HTMLElement {
  #started = false;

  connectedCallback() {
    const k = this.kigumi;
    if (this.#started || !k) return;
    this.#started = true;
    const zone = k.timeZone || timeZone;
    const root = this.attachShadow({ mode: "open" });
    root.append(Object.assign(document.createElement("link"), { rel: "stylesheet", href: new URL("calendar.css", import.meta.url).href }));
    calendarView(root, {
      fetch: (path, init) => k.fetch(path, init),
      entity: k.entityRef,
      entityPath: (ref) => k.entityPath(ref),
      go: (path) => k.navigate(path),
      keymap: k.keymap,
      // The page's zone: a sandboxed frame keeps no choice of its own.
      clock: { wall: (d) => wall(d, zone), unwall: (w) => unwall(w, zone), zone },
    });
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, CalendarTab);
