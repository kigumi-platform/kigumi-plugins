// The native mode: the element is put in the page itself, with the user's
// full session, for plugins the operator trusts.

import { setAction } from "./actions.js";
import { confirmOptions, dialogOptions, openConfirm, openDialog } from "./dialog.js";
import { setKey } from "./keymap.js";
import { notifier } from "./notify.js";
import { entityEvents } from "./events.js";
import { entityPath } from "./paths.js";
import { navigate, onTheme, request, setViewportVars, theme, toRequest, toResponse, visiblePart, watchViewport, withTimeout } from "./shared.js";

// place creates the element tag of extension d with a kigumi context, puts
// it in box and returns a function that stops its updates. dialog is the
// context's dialog: open for an extension, data and close in a dialog.
function place(box, d, data, tag, dialog) {
  const el = document.createElement(tag);
  const ctx = {
    ...data,
    theme: theme(),
    isolation: "native",
    fetch: async (path, init) => toResponse(await request(d.api, toRequest(path, init))),
    navigate,
    entityPath: (ref, extension) => entityPath(data.catalogPath, ref, extension),
    dialog,
    // A tab's or a dialog's shortcuts are the page's; a card's work while
    // the focus is in it.
    keymap: { set: (keys, f) => setKey(el, keys, f, d.placement === "tab" || !!dialog?.close) },
    notify: notifier(),
    confirm: async (options) => openConfirm(confirmOptions(d, options)),
    events: entityEvents(data.entityRef),
  };
  // Tabs and cards add actions to the entity's menu; dialogs do not.
  if (!dialog?.close) {
    ctx.actions = {
      register(action, run) {
        if (typeof run !== "function") throw new TypeError("actions: run must be a function");
        return setAction(el, action, run);
      },
    };
  }
  const offTheme = onTheme((t) => {
    ctx.theme = t;
    el.dispatchEvent(new CustomEvent("kigumi:theme", { detail: { theme: t } }));
  });
  el.kigumi = ctx;
  box.replaceChildren(el);
  ctx.viewport = visiblePart(el);
  setViewportVars(el, ctx.viewport);
  const unwatch = watchViewport(el, (v) => {
    ctx.viewport = v;
    setViewportVars(el, v);
    el.dispatchEvent(new CustomEvent("kigumi:viewport", { detail: { viewport: v } }));
  });
  return () => {
    offTheme();
    unwatch();
  };
}

// openDirect opens a dialog of extension d, its element in the page.
export async function openDirect(d, data, options) {
  const o = dialogOptions(d, options);
  await withTimeout(import(d.module), "loading the module");
  return openDialog(o, async (body, close) => {
    body.classList.add("ext-dialog-native");
    await withTimeout(customElements.whenDefined(o.element), "defining the element");
    return place(body, d, data, o.element, { data: o.data, close });
  });
}

export async function mount(slot, d, data) {
  await withTimeout(import(d.module), "loading the module");
  await withTimeout(customElements.whenDefined(d.element), "defining the element");
  place(slot, d, data, d.element, {
    open: (options) => openDirect(d, data, options),
  });
}
