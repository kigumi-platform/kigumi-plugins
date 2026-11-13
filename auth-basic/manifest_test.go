package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestPrintManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	env := map[string]string{"KIGUMI_PLUGIN_NAME": "renamed"}
	if code := realMain([]string{"--manifest"}, func(k string) string { return env[k] }, nil, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var m struct {
		Name         string         `json:"name"`
		ConfigSchema map[string]any `json:"configSchema"`
	}
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.Name != "renamed" {
		t.Fatalf("%v %q: %s", err, m.Name, out.String())
	}
}
