package main

import (
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol,
// the contracts it provides and the plugin's own API.
var contracts = plugintest.New(testToken).Provides(facts.Capability, findings.Capability, uiCapability).API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")
