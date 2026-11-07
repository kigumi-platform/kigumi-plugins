package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol and the contract of ui.v1.
var contracts = plugintest.New(tok).Provides("ui.v1").Config("README.md")

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
