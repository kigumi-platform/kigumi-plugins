package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The chart's scale: round whole numbers from 0 that reach the largest.
func TestChartTicks(t *testing.T) {
	n := node(t)
	dir := t.TempDir()
	b, err := os.ReadFile("web/chart.js")
	if err != nil {
		t.Fatal(err)
	}
	js := strings.Replace(string(b), `"/_kigumi/ui/time.js"`, `"./time.mjs"`, 1)
	script := `
import assert from "node:assert/strict";
import { ticks } from "./chart.mjs";
assert.deepEqual(ticks(0), [0, 1]);
assert.deepEqual(ticks(1), [0, 1]);
assert.deepEqual(ticks(3), [0, 1, 2, 3]);
assert.deepEqual(ticks(9), [0, 5, 10]);
assert.deepEqual(ticks(40), [0, 10, 20, 30, 40]);
assert.deepEqual(ticks(730), [0, 200, 400, 600, 800]);
`
	for name, body := range map[string]string{"chart.mjs": js, "time.mjs": "export const formatDate = String;", "test.mjs": script} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(n, "test.mjs")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
