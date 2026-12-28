// Command audit-sink-http keeps core's audit log in a log service over
// HTTP: any endpoint taking JSON lines, Splunk's HTTP Event Collector,
// Elasticsearch or OpenSearch, or Datadog (audit-sink.v1).
package main

import (
	"os"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
)

const (
	defaultPluginName = "audit-sink-http"
)

var plugin = auditsink.Plugin{
	Name: defaultPluginName, Version: buildinfo.Version(), Title: "Audit to HTTP",
	Description:  "Keeps core's audit log in a log service over HTTP: JSON lines, Splunk HEC, Elasticsearch or Datadog",
	ConfigSchema: configSchema, Configure: configure,
}

func main() {
	os.Exit(auditsink.Main(plugin, os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}
