package main

import (
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol
// and the contracts the plugin provides.
var contracts = plugintest.New(testToken).Provides(capability, validatorCapability, entityUICapability, "picker.v1").
	API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")
