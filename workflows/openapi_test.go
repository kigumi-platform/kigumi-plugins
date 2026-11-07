package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/openapitest"
)

// apiSpec checks every response the tests get against the contracts of the
// capabilities this plugin provides.
var apiSpec = openapitest.NewSuite().
	Token(testToken).
	Contract("catalog-entity-ui.v1")

func TestMain(m *testing.M) { os.Exit(apiSpec.Main(m)) }
