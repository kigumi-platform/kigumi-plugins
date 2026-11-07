package main

import (
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/openapitest"
)

// apiSpec checks every response the tests get against the contracts of the
// capabilities this plugin provides.
var apiSpec = openapitest.NewSuite().
	Token(testToken).
	Contract("catalog-source.v1")
