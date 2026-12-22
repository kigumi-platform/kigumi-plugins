package main

import (
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol and the contract of registry.v1.
var contracts = plugintest.New(testToken).Provides("registry.v1").Config("README.md")
