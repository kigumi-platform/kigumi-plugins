// Keys as extensions name them (kigumi.keymap.set) and as the keyboard
// gives them, in one spelling, for the page (keymap.js) and for a sandboxed
// frame, which runs its own shortcuts while the focus is in it. Nothing here
// listens.
//
// Keys are written as modifiers and a key joined by "+": "mod+k",
// "ctrl+shift+p", "/". "mod" is Cmd on Apple systems and Ctrl elsewhere.
// Shift is part of a symbol ("?", not "shift+/"). Escape and Tab are not an
// extension's to take.

const MAC = /Mac|iPhone|iPad/.test(globalThis.navigator?.platform ?? "");
const MODS = ["ctrl", "alt", "shift", "meta"];
const NAMED = /^(enter|space|backspace|delete|insert|home|end|pageup|pagedown|arrow(up|down|left|right)|f([1-9]|1[0-2]))$/;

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

// shortcut is the keydown e as a combo, or null when it is no one's: it
// is taken, mid-composition, or a key with no Ctrl, Cmd or Alt typed into
// a field.
export function shortcut(e) {
  if (e.defaultPrevented || e.isComposing || !e.key) return null;
  if (!(e.ctrlKey || e.metaKey || e.altKey) && editing(e)) return null;
  const key = e.key === " " ? "space" : e.key.toLowerCase();
  return join(new Set(MODS.filter((m) => e[`${m}Key`])), key);
}

function editing(e) {
  const t = e.composedPath()[0];
  const is = (name) => typeof globalThis[name] === "function" && t instanceof globalThis[name];
  return is("HTMLInputElement") || is("HTMLTextAreaElement") || is("HTMLSelectElement") || !!t?.isContentEditable;
}
