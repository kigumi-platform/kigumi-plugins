package main

import (
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol,
// software-source.v1 and the plugin's own API.
var contracts = plugintest.New(testToken).Provides(software.Capability, uiCapability).API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")
