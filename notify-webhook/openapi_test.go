package main

import (
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol and the contract of notify-channel.v1.
var contracts = plugintest.New(testToken).Provides("notify-channel.v1", "entity-validator.v1", "catalog-entity-ui.v1").Config("README.md")
