// Command audit-sink-syslog keeps core's audit log on a syslog server:
// RFC 5424 messages over TLS (RFC 5425), or plain TCP to a relay on the
// same host (audit-sink.v1).
package main

import (
	"os"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
)

const (
	defaultPluginName = "audit-sink-syslog"
)

var plugin = auditsink.Plugin{
	Name: defaultPluginName, Version: buildinfo.Version(), Title: "Audit to syslog",
	Description:  "Keeps core's audit log on a syslog server: RFC 5424 over TLS, or TCP to a local relay",
	ConfigSchema: configSchema, Configure: configure,
}

func main() {
	os.Exit(auditsink.Main(plugin, os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}
