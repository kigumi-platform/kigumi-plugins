package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol and the contracts of workflow.v1 and entity-validator.v1.
var contracts = plugintest.New(testToken).Provides("workflow.v1", "entity-validator.v1").Config("README.md")

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
