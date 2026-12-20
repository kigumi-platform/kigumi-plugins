package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// humanLayout is part of a Go time layout for people: a clock, a month
// name next to its day, or a zone name. With a space in the string it is
// text for people; machine layouts (RFC 3339, file names, syslog) have
// none and stay allowed.
var humanLayout = regexp.MustCompile(`15:04|\bJan(uary)? _?2\b|\b_?2 Jan(uary)?\b|\bMST\b`)

// pageTime is how a page writes a time in the browser's zone, not the one
// the person chose: a formatter without a timeZone, or toLocale*String.
var pageTime = regexp.MustCompile(`toLocale(Date|Time)String|\.toLocaleString\(\)|Intl\.DateTimeFormat\(`)

// Times written for people go through the Go SDK's timezone package, so
// they come out in the reader's zone with the zone written, and pages
// format them with time.js or a formatter given a timeZone, so a page
// shows the zone the person chose (see ../kigumi/docs/time-zones.md).
func TestTimeText(t *testing.T) {
	gos, pages := 0, 0
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, "../"))
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "node_modules", "vendor", "data", "bin":
				return filepath.SkipDir
			}
			if rel == "sdk/go/timezone" {
				return filepath.SkipDir
			}
			return nil
		}
		if ext := filepath.Ext(p); (ext == ".js" || ext == ".html") && strings.Contains(rel, "/web/") &&
			rel != "ui-shell/web/time.js" && rel != "ui-shell/web/telemetry.js" {
			pages++
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
					continue
				}
				if m := pageTime.FindString(line); m != "" && !(m == "Intl.DateTimeFormat(" && strings.Contains(line, "timeZone")) {
					t.Errorf("%s:%d: %q: format times with /_kigumi/ui/time.js (or give the formatter a timeZone), so pages show the zone the person chose", rel, i+1, m)
				}
			}
			return nil
		}
		if filepath.Ext(p) != ".go" || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		gos++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, s := range goStrings(b) {
			if strings.Contains(s, " ") && humanLayout.MatchString(s) {
				t.Errorf("%s: %q: write times for people with the SDK's timezone.Format, FormatDate or notify.v1 timestamps", rel, s)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if gos < 200 || pages < 40 {
		t.Errorf("only %d Go files and %d page files read", gos, pages)
	}
}
