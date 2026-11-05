// The native mode: the element is put in the page itself, with the user's
// full session, for plugins the operator trusts.

import { entityPath } from "./paths.js";
import { navigate, onTheme, request, setViewportVars, theme, toRequest, toResponse, visiblePart, watchViewport, withTimeout } from "./shared.js";

export async function mount(slot, d, data) {
  await withTimeout(import(d.module), "loading the module");
  await withTimeout(customElements.whenDefined(d.element), "defining the element");
  const el = document.createElement(d.element);
  const ctx = {
    ...data,
    theme: theme(),
    isolation: "native",
    fetch: async (path, init) => toResponse(await request(d.api, toRequest(path, init))),
    navigate,
    entityPath: (ref, extension) => entityPath(data.catalogPath, ref, extension),
  };
  onTheme((t) => {
    ctx.theme = t;
    el.dispatchEvent(new CustomEvent("kigumi:theme", { detail: { theme: t } }));
  });
  el.kigumi = ctx;
  slot.replaceChildren(el);
  ctx.viewport = visiblePart(el);
  setViewportVars(el, ctx.viewport);
  watchViewport(el, (v) => {
    ctx.viewport = v;
    setViewportVars(el, v);
    el.dispatchEvent(new CustomEvent("kigumi:viewport", { detail: { viewport: v } }));
  });
}
