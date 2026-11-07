package main

import (
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol and the contract of catalog-source.v1.
var contracts = plugintest.New(testToken).Provides("catalog-source.v1").Config("README.md")
