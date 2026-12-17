package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// Show empty fields, run in node: every field of the schema in its order,
// those the event lacks as null, nested ones too, and fields the schema
// does not know kept.
func TestWithEmpty(t *testing.T) {
	n, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	src, err := os.ReadFile("web/render.js")
	if err != nil {
		t.Fatal(err)
	}
	fn := regexp.MustCompile(`(?ms)^export function withEmpty\(.*?^}\n`).Find(src)
	if fn == nil {
		t.Fatal("withEmpty not found in render.js")
	}
	dir := t.TempDir()
	script := string(fn) + `
import assert from "node:assert/strict";
const schema = ` + string(audit.Schema) + `;
const out = withEmpty({ type: "a.b.c", actor: { type: "user", sub: "u" }, later: 1, changes: [{ field: "x" }] }, schema);
assert.deepEqual(Object.keys(out).slice(0, 3), ["schemaVersion", "id", "time"]);
assert.equal(out.later, 1);
assert.equal(out.reason, null);
assert.equal(out.actor.sub, "u");
assert.equal(out.actor.provider, null);
assert.deepEqual(out.request, { id: null, traceId: null, method: null, route: null, status: null, durationMs: null });
assert.deepEqual(out.changes, [{ field: "x", from: null, to: null, redacted: null, truncated: null }]);
for (const k of Object.keys(schema.properties)) assert.ok(k in out, k);
`
	if err := os.WriteFile(filepath.Join(dir, "t.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, filepath.Join(dir, "t.mjs")).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
