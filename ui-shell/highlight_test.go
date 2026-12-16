package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// JSON and YAML split into the kit's highlight groups, run in node; the
// text put back together is always the code, unchanged.
func TestHighlight(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	b, err := os.ReadFile("web/highlight.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "highlight.mjs"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { tokens, MAX } from "./highlight.mjs";

const groups = (code, lang) => tokens(code, lang).filter(([g]) => g).map(([g, t]) => g + ":" + t);
const whole = (code, lang) => tokens(code, lang).map(([, t]) => t).join("");

const json = '{\n  "name": "a \\"b\\"",\n  "n": -1.5e3,\n  "ok": true,\n  "none": null,\n  "list": ["x", 2]\n}';
assert.deepEqual(groups(json, "json"), [
  'attribute:"name"', 'string:"a \\"b\\""', 'attribute:"n"', "number:-1.5e3", 'attribute:"ok"', "constant:true",
  'attribute:"none"', "constant:null", 'attribute:"list"', 'string:"x"', "number:2",
]);
assert.equal(whole(json, "json"), json);

const yaml = [
  "---",
  "apiVersion: kigumi/v1  # the version",
  "metadata:",
  "  name: payments",
  '  title: "Payments #1"',
  "  replicas: 3",
  "  enabled: false",
  "  tags:",
  "    - web",
  "    - name: x",
  "# a comment",
  "url: http://example.com/a#b",
  "labels: {}",
  "",
].join("\n");
assert.deepEqual(groups(yaml, "yaml"), [
  "keyword:---", "attribute:apiVersion", "string:kigumi/v1", "comment:# the version", "attribute:metadata", "attribute:name", "string:payments",
  "attribute:title", 'string:"Payments #1"', "attribute:replicas", "number:3", "attribute:enabled", "constant:false",
  "attribute:tags", "string:web", "attribute:name", "string:x", "comment:# a comment", "attribute:url", "string:http://example.com/a#b", "attribute:labels",
]);
assert.equal(whole(yaml, "yaml"), yaml);

// Another language, or too much, stays plain.
assert.deepEqual(tokens("x = 1", "toml"), [["", "x = 1"]]);
const big = "1".repeat(MAX + 1);
assert.deepEqual(tokens(big, "json"), [["", big]]);
`
	if err := os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, filepath.Join(dir, "test.mjs")).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
