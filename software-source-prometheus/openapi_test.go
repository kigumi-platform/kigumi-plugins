package main

import (
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol
// and the contract of software-source.v1.
var contracts = plugintest.New(testToken).Provides(software.Capability).Config("README.md")
