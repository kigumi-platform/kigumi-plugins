// Keyboard shortcuts extensions ask for (kigumi.keymap.set): the page
// listens, so a shortcut works without the focus in the extension, and keeps
// the browser from acting on one an extension holds (Ctrl+K) at once, which
// a sandboxed extension, answering a moment later, could not.
//
// Which extension a key goes to depends on where the user is, never on
// which asked first: the one the focus is in; else, while a modal dialog is
// open, the dialog's; else the page's tab (at most one), whose shortcuts are
// the page's. A card's shortcuts work only while the focus is in it.
//
// Keys are spelled as keys.js says. A shortcut with no Ctrl, Cmd or Alt is
// left alone while the user types in a field. Escape and Tab are not an
// extension's to take: Escape closes whatever is on top (a menu, a dialog)
// and Tab moves the focus.
//
// The page does not hear keys pressed while the focus is in a sandboxed
// frame: the frame runs its own shortcuts then (sandbox.js).

import { combo, shortcut } from "./keys.js";

const bindings = new Map(); // combo -> Set of {owner, f, page}

// holder is the binding of list the key goes to, by the rules above.
function holder(list, e) {
  const live = [...list].filter((b) => b.owner.isConnected);
  const path = e.composedPath();
  const focused = live.find((b) => path.includes(b.owner));
  if (focused) return focused;
  const modal = document.querySelector("dialog:modal");
  if (modal) return live.find((b) => b.page && modal.contains(b.owner));
  return live.find((b) => b.page && !b.owner.closest("dialog"));
}

function onKey(e) {
  const list = bindings.get(shortcut(e));
  if (!list) return;
  const b = holder(list, e);
  if (!b) return;
  e.preventDefault();
  e.stopImmediatePropagation();
  b.f({ key: e.key, code: e.code, ctrlKey: e.ctrlKey, metaKey: e.metaKey, altKey: e.altKey, shiftKey: e.shiftKey, repeat: e.repeat });
}
addEventListener("keydown", onKey, true);

// setKey binds keys for the extension in owner (its box or frame) to f,
// which gets the key's fields, and returns the function that unbinds them.
// page says the shortcut is the page's (a tab's, or a dialog's while it is
// open); otherwise it works only while the focus is in owner.
export function setKey(owner, keys, f, page) {
  const c = combo(keys);
  if (!bindings.has(c)) bindings.set(c, new Set());
  const list = bindings.get(c);
  for (const b of list) if (b.owner === owner) list.delete(b);
  const b = { owner, f, page: !!page };
  list.add(b);
  return () => list.delete(b);
}
