package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// dev.js, run in node: when a page is out of date, and what it shows.
func TestDevScript(t *testing.T) {
	n := node(t)
	src, err := filepath.Abs("web/dev.js")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "dev.mjs")
	js := `
import assert from "node:assert/strict";
import { stale, notes } from "` + src + `";
assert.equal(stale({ age: 100 }, 5000), true, "changed after the page was opened");
assert.equal(stale({ age: 5000 }, 100), false, "opened after the change");
for (const bad of [null, {}, { age: "1" }]) assert.equal(stale(bad, 5000), false);
const since = "2026-01-01T00:00:00Z";
const state = { age: 1, plugins: [
  { name: "a", state: "building", since },
  { name: "b", state: "build-failed", since, output: "main.go:3" },
  { name: "c", state: "not-ready", since },
  { name: "kigumi.yml", state: "config-rejected", since, output: "line 3" },
  { name: "kigumi.yml", state: "restart-needed", since: "later", output: "server.listen" },
  { name: "d", state: "from-a-newer-core", since },
] };
const got = notes(state);
assert.deepEqual(got.names, ["a"]);
assert.deepEqual(got.problems.map((p) => p.title), ["b didn't build", "c was built, but doesn't run", "kigumi.yml has a problem", "Some of kigumi.yml needs a restart"]);
assert.equal(got.problems[0].output, "main.go:3");
const closed = new Set([got.problems[0].key]);
assert.equal(notes(state, closed).problems.length, 3, "closed");
state.plugins[1].since = "again";
assert.equal(notes(state, closed).problems.length, 4, "it failed again");
assert.equal(notes(null).problems.length, 0);
`
	if err := os.WriteFile(script, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, script).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// Pages load it only while kigumi dev runs core.
func TestDevServed(t *testing.T) {
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if a := (*set)["dev.js"]; a == nil || !strings.HasPrefix(a.contentType, "text/javascript") {
		t.Fatal("dev.js is not served as a script")
	}
	if js := string((*set)["shell.js"].body); !strings.Contains(js, `if (me?.dev !== true) return;`) || strings.Count(js, `"/_kigumi/ui/dev.js"`) != 1 {
		t.Error("shell.js does not load dev.js only for me.dev")
	}
}

// Every colour dev.js uses is one of kit.css's: with another name it would
// show its fallback, which only fits the light theme.
func TestDevTokens(t *testing.T) {
	js, err := os.ReadFile("web/dev.js")
	if err != nil {
		t.Fatal(err)
	}
	css, err := os.ReadFile("web/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	used := regexp.MustCompile(`var\((--k-[a-z-]+)`).FindAllStringSubmatch(string(js), -1)
	if len(used) == 0 {
		t.Fatal("no kit colours found in dev.js")
	}
	for _, m := range used {
		if !strings.Contains(string(css), "\n  "+m[1]+":") {
			t.Errorf("kit.css has no %s", m[1])
		}
	}
}
