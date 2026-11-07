package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol and the contract of catalog-entity-ui.v1.
var contracts = plugintest.New(testToken).Provides("catalog-entity-ui.v1")

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
