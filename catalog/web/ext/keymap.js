// Keyboard shortcuts extensions ask for (kigumi.keymap.set): the page
// listens, so a shortcut works wherever the focus is on the page, and keeps
// the browser from acting on one an extension claims (Ctrl+K) at once,
// which a sandboxed extension, answering a moment later, could not.
//
// Keys are written as modifiers and a key joined by "+": "mod+k",
// "ctrl+shift+p", "/". "mod" is Cmd on Apple systems and Ctrl elsewhere. A
// shortcut with no Ctrl, Cmd or Alt is left alone while the user types in
// a field. Shift is part of a symbol ("?", not "shift+/"). One extension
// holds a shortcut at a time.

const MAC = /Mac|iPhone|iPad/.test(navigator.platform);
const MODS = ["ctrl", "alt", "shift", "meta"];
const NAMED = /^(escape|enter|tab|space|backspace|delete|insert|home|end|pageup|pagedown|arrow(up|down|left|right)|f([1-9]|1[0-2]))$/;
const bindings = new Map(); // combo -> {owner, f}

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

function onKey(e) {
  if (e.defaultPrevented || e.isComposing || !e.key) return;
  const b = bindings.get(eventCombo(e));
  if (!b?.owner.isConnected) return;
  if (!(e.ctrlKey || e.metaKey || e.altKey) && editing(e)) return;
  // Behind a modal dialog only what is in it takes keys.
  const modal = document.querySelector("dialog:modal");
  if (modal && !modal.contains(b.owner)) return;
  e.preventDefault();
  e.stopImmediatePropagation();
  b.f({ key: e.key, code: e.code, ctrlKey: e.ctrlKey, metaKey: e.metaKey, altKey: e.altKey, shiftKey: e.shiftKey, repeat: e.repeat });
}
addEventListener("keydown", onKey, true);

// setKey binds keys for the extension in owner (its box or frame) to f,
// which gets the key's fields, and returns the function that unbinds them.
export function setKey(owner, keys, f) {
  const c = combo(keys);
  const held = bindings.get(c);
  if (held && held.owner !== owner && held.owner.isConnected) throw new Error(`keymap: ${keys} is taken`);
  const b = { owner, f };
  bindings.set(c, b);
  return () => {
    if (bindings.get(c) === b) bindings.delete(c);
  };
}
