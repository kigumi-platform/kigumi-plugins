// An extension's live events (the context's events): those of the shell's
// stream of core's event hub whose subject is the entity the extension is
// on, without data, and relist when some may have been missed. Every mode
// gets the same: a sandboxed one through the bridge.

// shellEvents is the shell's live events, null on a page without them.
function shellEvents() {
  return document.querySelector("kigumi-shell")?.events ?? null;
}

// entityEvents answers {on(type, f), live} for the entity ref.
export function entityEvents(ref) {
  const want = String(ref ?? "").toLowerCase();
  return {
    get live() {
      return shellEvents()?.live === true;
    },
    on(type, f) {
      if (typeof type !== "string" || typeof f !== "function") throw new TypeError("events.on: a type and a function are required");
      const live = shellEvents();
      if (!live || !want) return () => {};
      return live.on("*", (ev) => {
        if (ev?.type === "relist") {
          f({ type: "relist", relist: true });
          return;
        }
        if ((type !== "*" && ev?.type !== type) || String(ev?.subject ?? "").toLowerCase() !== want) return;
        f({ type: ev.type, subject: ev.subject, id: ev.id, time: ev.time });
      });
    },
  };
}
