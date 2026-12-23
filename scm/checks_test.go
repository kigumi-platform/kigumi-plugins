package main

import (
	"testing"

	"github.com/drone/go-scm/scm"
)

// A pull request's checks: the newest status of each context counts.
func TestRollup(t *testing.T) {
	st := func(label string, state scm.State) *scm.Status { return &scm.Status{Label: label, State: state} }
	for want, sts := range map[string][]*scm.Status{
		"none":    nil,
		"success": {st("ci/test", scm.StateSuccess), st("kigumi/build", scm.StateSuccess)},
		"pending": {st("ci/test", scm.StateSuccess), st("kigumi/build", scm.StatePending)},
		"failure": {st("ci/test", scm.StateFailure), st("kigumi/build", scm.StatePending)},
	} {
		if got := rollup(sts); got != want {
			t.Errorf("%v: %s, want %s", sts, got, want)
		}
	}
	// Retried: the newer success stands for the older failure.
	if got := rollup([]*scm.Status{st("ci/test", scm.StateSuccess), st("ci/test", scm.StateFailure)}); got != "success" {
		t.Errorf("retried: %s", got)
	}
}

// Every host type has a web address for a branch.
func TestBranchHref(t *testing.T) {
	for _, typ := range hostTypes {
		if got := branchHref(typ, "https://git.example.com/acme/platform", "feature/x"); got == "" {
			t.Errorf("%s has no branch address", typ)
		}
	}
	if got := branchHref(typeGitHub, "https://github.com/acme/platform/", "feature/x"); got != "https://github.com/acme/platform/tree/feature%2Fx" {
		t.Errorf("github: %s", got)
	}
}
