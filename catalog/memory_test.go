package main

import (
	"encoding/json"
	"fmt"
	"runtime"
	"testing"
)

// What the catalog keeps of each entity between loads stays small, and
// loading again keeps nothing of the load before. Nodes kept by accident
// take ten times as much. docs/operations/sizing.md in core has what this
// makes for a whole catalog.
func TestMemoryPerEntity(t *testing.T) {
	const n, most = 5000, 6 << 10
	items := make([]map[string]any, n)
	for i := range items {
		items[i] = map[string]any{"location": fmt.Sprintf("f%d.yaml", i/20), "line": 1, "document": map[string]any{
			"apiVersion": "kigumi/v1", "kind": "Component",
			"metadata": map[string]any{"name": fmt.Sprint("service-", i), "title": fmt.Sprint("Service ", i), "description": "Handles payments and orders, with a line of text about what it does",
				"labels": map[string]any{"env": "prod"}, "annotations": map[string]any{"example.com/dashboard": fmt.Sprint("https://grafana.example.com/d/", i)}, "tags": []string{"go", "payments"}},
			"spec": map[string]any{"type": "service", "lifecycle": "production", "dependsOn": []string{fmt.Sprint("service-", i*7%n)}}}}
	}
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		t.Fatal(err)
	}
	items = nil
	heap := func() int {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int(m.HeapAlloc)
	}
	var docs []sourceDoc
	var x *index
	load := func() {
		if docs, _, err = parseDocuments("fs", raw); err != nil {
			t.Fatal(err)
		}
		x = buildFromSources("", []*sourceState{{name: "fs", docs: docs}}, nil, nil)
	}
	before := heap()
	load()
	first := heap() - before
	if first/n > most {
		t.Errorf("%d bytes for each entity, want at most %d", first/n, most)
	}
	for range 3 {
		load()
	}
	if last := heap() - before; last > first+first/4 {
		t.Errorf("%d bytes after three more loads, %d after the first: a load keeps something of the one before", last, first)
	}
	t.Logf("%d bytes for each entity", first/n)
	runtime.KeepAlive(docs)
	runtime.KeepAlive(x)
	runtime.KeepAlive(raw)
}
