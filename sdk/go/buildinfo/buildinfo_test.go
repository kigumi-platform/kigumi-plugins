package buildinfo

import (
	"runtime/debug"
	"testing"
)

func TestVersion(t *testing.T) {
	vcs := func(modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs.revision", Value: "b20082e843b7fae7"}, {Key: "vcs.modified", Value: modified}}
	}
	info := func(v string, s []debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: v}, Settings: s}
	}
	for _, tc := range []struct {
		name, stamped string
		bi            *debug.BuildInfo
		want          string
	}{
		{"the build's", "1.4.0", info("v1.3.0", nil), "v1.4.0"},
		{"the build's, as a tag", "v1.4.0", nil, "v1.4.0"},
		{"the build's, of a commit", "dev-b20082e843b7", nil, "dev-b20082e843b7"},
		{"set to nothing", "", info("(devel)", nil), "dev"},
		{"release", "dev", info("v1.4.0-alpha.5", nil), "v1.4.0-alpha.5"},
		{"commit", "dev", info("v0.0.0-20261122020307-b20082e843b7", vcs("false")), "dev+b20082e"},
		{"after a tag", "dev", info("v1.4.1-0.20261122020307-b20082e843b7+dirty", vcs("true")), "dev+b20082e-dirty"},
		{"devel", "dev", info("(devel)", vcs("false")), "dev+b20082e"},
		{"nothing known", "dev", info("(devel)", nil), "dev"},
		{"no build info", "dev", nil, "dev"},
	} {
		if got := versionOf(tc.stamped, tc.bi); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if Version() == "" {
		t.Error("Version is empty")
	}
}
