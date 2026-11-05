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
// Keys are written as modifiers and a key joined by "+": "mod+k",
// "ctrl+shift+p", "/". "mod" is Cmd on Apple systems and Ctrl elsewhere. A
// shortcut with no Ctrl, Cmd or Alt is left alone while the user types in
// a field. Shift is part of a symbol ("?", not "shift+/"). Escape and Tab
// are not an extension's to take: Escape closes whatever is on top (a menu,
// a dialog) and Tab moves the focus.

const MAC = /Mac|iPhone|iPad/.test(navigator.platform);
const MODS = ["ctrl", "alt", "shift", "meta"];
const NAMED = /^(enter|space|backspace|delete|insert|home|end|pageup|pagedown|arrow(up|down|left|right)|f([1-9]|1[0-2]))$/;
const bindings = new Map(); // combo -> Set of {owner, f, page}

const join = (mods, key) => {
  if (key.length === 1 && !/[a-z0-9]/.test(key)) mods.delete("shift");
  return [...MODS.filter((m) => mods.has(m)), key].join("+");
};

// combo is keys in one spelling: the modifiers in MODS' order, then the key.
export function combo(keys) {
  const parts = String(keys).toLowerCase().split("+");
  // "+" itself is a key: "ctrl++".
  if (parts.at(-1) === "" && parts.length > 1) parts.splice(-2, 2, "+");
  const key = parts.pop();
  const mods = new Set();
  for (const p of parts) {
    const m = p === "mod" ? (MAC ? "meta" : "ctrl") : p === "cmd" ? "meta" : p === "option" ? "alt" : p;
    if (!MODS.includes(m)) throw new TypeError(`keymap: ${p} is not a modifier`);
    mods.add(m);
  }
  if (key === "escape" || key === "esc" || key === "tab") throw new TypeError(`keymap: ${key} is the page's`);
  if (!(key.length === 1 || NAMED.test(key))) throw new TypeError(`keymap: ${key} is not a key`);
  return join(mods, key === " " ? "space" : key);
}

function eventCombo(e) {
  const key = e.key === " " ? "space" : e.key.toLowerCase();
  return join(new Set(MODS.filter((m) => e[`${m}Key`])), key);
}

function editing(e) {
  const t = e.composedPath()[0];
  return t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement || !!t?.isContentEditable;
}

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
  if (e.defaultPrevented || e.isComposing || !e.key) return;
  const list = bindings.get(eventCombo(e));
  if (!list) return;
  if (!(e.ctrlKey || e.metaKey || e.altKey) && editing(e)) return;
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
