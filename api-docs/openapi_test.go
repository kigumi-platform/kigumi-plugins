package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol.
var contracts = plugintest.New(testToken).Config("README.md")

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
