// Command audit-sink-s3 keeps core's audit log in S3 or S3-compatible
// object storage, each batch an object under a retention lock when the
// bucket has Object Lock (audit-sink.v1).
package main

import (
	"os"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
)

const (
	defaultPluginName = "audit-sink-s3"
)

var plugin = auditsink.Plugin{
	Name: defaultPluginName, Version: buildinfo.Version(), Title: "Audit to S3",
	Description:  "Keeps core's audit log in S3-compatible object storage, under a retention lock",
	ConfigSchema: configSchema, Configure: configure,
}

func main() {
	os.Exit(auditsink.Main(plugin, os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}
