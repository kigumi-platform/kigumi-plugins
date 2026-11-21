package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The keys extensions name and the keys pressed, in one spelling, run in
// node: the page (keymap.js) and a sandboxed frame (sandbox.js) both match
// by them, so a shortcut works the same wherever the focus is.
func TestExtKeys(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keys.mjs"), []byte(readWeb(t, "ext/keys.js")), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { combo, shortcut } from "./keys.mjs";

// Names: modifiers in one order, mod as Ctrl off Apple systems, shift part
// of a symbol, "+" a key itself.
assert.equal(combo("Shift+Ctrl+P"), "ctrl+shift+p");
assert.equal(combo("mod+k"), "ctrl+k");
assert.equal(combo("cmd+k"), "meta+k");
assert.equal(combo("option+x"), "alt+x");
assert.equal(combo("shift+?"), "?");
assert.equal(combo("ctrl++"), "ctrl++");
assert.equal(combo("+"), "+");
assert.equal(combo("Space"), "space");
assert.equal(combo("ArrowUp"), "arrowup");
for (const bad of ["escape", "esc", "tab", "hyper+k", "ctrl+abc"]) assert.throws(() => combo(bad), TypeError, bad);

// Presses: the same spelling, or null when no one's.
const path = (t) => () => [t];
const press = (init, target = {}) => ({ composedPath: path(target), defaultPrevented: false, isComposing: false, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...init });
assert.equal(shortcut(press({ key: "j" })), "j");
assert.equal(shortcut(press({ key: "J", shiftKey: true })), "shift+j");
assert.equal(shortcut(press({ key: "?", shiftKey: true })), "?");
assert.equal(shortcut(press({ key: "+", shiftKey: true })), combo("+"));
assert.equal(shortcut(press({ key: "-" })), combo("-"));
assert.equal(shortcut(press({ key: "K", ctrlKey: true, shiftKey: true })), combo("ctrl+shift+k"));
assert.equal(shortcut(press({ key: " " })), "space");
assert.equal(shortcut(press({ key: "j", defaultPrevented: true })), null);
assert.equal(shortcut(press({ key: "j", isComposing: true })), null);
assert.equal(shortcut(press({ key: "" })), null);
// Typed into a field: plain keys are the field's; with Ctrl, Cmd or Alt
// they are shortcuts still.
class HTMLInputElement {}
globalThis.HTMLInputElement = HTMLInputElement;
assert.equal(shortcut(press({ key: "j" }, new HTMLInputElement())), null);
assert.equal(shortcut(press({ key: "j" }, { isContentEditable: true })), null);
assert.equal(shortcut(press({ key: "k", ctrlKey: true }, new HTMLInputElement())), "ctrl+k");
assert.equal(shortcut(press({ key: "k", altKey: true }, { isContentEditable: true })), "alt+k");
console.log("ok");
`
	if err := os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(n, "test.mjs")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
