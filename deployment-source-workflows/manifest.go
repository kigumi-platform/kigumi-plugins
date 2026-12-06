package main

import (
	"encoding/json"
	"fmt"
	"io"
)

// writeManifest prints the manifest with --manifest, so tools such as
// kigumi validate can check a configuration without running the plugin. It
// needs no token, config or core: the manifest is the plugin's defaults.
func writeManifest(stdout, stderr io.Writer, name string) int {
	s := &server{name: defaultPluginName}
	if name != "" {
		s.name = name
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s.manifest()); err != nil {
		fmt.Fprintf(stderr, "deployment-source-workflows: %v\n", err)
		return 1
	}
	return 0
}
