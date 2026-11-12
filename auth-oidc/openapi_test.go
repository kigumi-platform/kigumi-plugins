package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol and the contract of auth.v1.
var contracts = plugintest.New(testToken).Provides("auth.v1").API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
