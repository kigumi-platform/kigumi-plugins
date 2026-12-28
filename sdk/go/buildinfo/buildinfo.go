// Package buildinfo tells which build of a plugin runs, for its manifest's
// version, so nobody writes a version by hand:
//
//	"version": buildinfo.Version(),
//
// A plugin installed with go install …@v1.4.0 is v1.4.0. One built from a
// checkout is dev and the commit. A build without either, such as in a
// container, sets it:
//
//	go build -ldflags "-X kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo.version=1.4.0"
package buildinfo

import (
	"regexp"
	"runtime/debug"
	"sync"
)

// version is set at build time, see the package's comment.
var version = "dev"

// Version is the version the build set; else the release go install
// recorded; else dev and the commit, such as dev+b20082e, with -dirty for
// uncommitted changes; else dev. It is never empty. A release starts with v
// however it was built, though image tags have none.
var Version = sync.OnceValue(func() string {
	bi, _ := debug.ReadBuildInfo()
	return versionOf(version, bi)
})

// pseudoVersion matches the time and commit in a Go pseudo-version, such as
// v0.0.0-20261122020307-b20082e843b7: a build of a commit, not a release.
var pseudoVersion = regexp.MustCompile(`-(?:\d+\.)?\d{14}-[0-9a-f]{12}(?:\+|$)`)

func versionOf(stamped string, bi *debug.BuildInfo) string {
	if stamped != "dev" && stamped != "" {
		if stamped[0] >= '0' && stamped[0] <= '9' {
			return "v" + stamped
		}
		return stamped
	}
	if bi == nil {
		return "dev"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" && !pseudoVersion.MatchString(v) {
		return v
	}
	var rev, dirty string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "-dirty"
			}
		}
	}
	if rev == "" {
		return "dev"
	}
	return "dev+" + rev[:min(7, len(rev))] + dirty
}
