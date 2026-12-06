package main

import (
	"strings"
	"testing"
)

// The tab knows no deploy tool: what one is called and links to comes from
// its answers, so the page names none.
func TestWebNamesNoTool(t *testing.T) {
	a, ok := assets["tab.js"]
	if !ok {
		t.Fatal("tab.js is not served")
	}
	for _, tool := range []string{"dagu", "argo", "flux"} {
		if strings.Contains(strings.ToLower(string(a.body)), tool) {
			t.Errorf("tab.js names %s", tool)
		}
	}
}
