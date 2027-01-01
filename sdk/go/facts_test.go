package sdk_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestScorecardsListsFacts checks that scorecards' README lists the facts of
// every plugin that offers some, which is where people look for what they can
// check.
func TestScorecardsListsFacts(t *testing.T) {
	b, err := os.ReadFile(root + "scorecards/README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, list, ok := strings.Cut(string(b), "### Where facts come from\n")
	list, _, _ = strings.Cut(list, "\n## ")
	if !ok {
		t.Fatal("scorecards/README.md doesn't tell where facts come from")
	}
	guide, err := os.ReadFile(contractsGuide)
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("(?m)^\\| `fact-source.v1` \\| ([^|]+) \\|").FindStringSubmatch(string(guide))
	if row == nil {
		t.Fatal("guides/contracts.md has no row for fact-source.v1")
	}
	for _, m := range regexp.MustCompile(`\[([a-z-]+)\]`).FindAllStringSubmatch(row[1], -1) {
		if !strings.Contains(list, "["+m[1]+"](../"+m[1]+"/") {
			t.Errorf("scorecards/README.md has no row with the facts of %s", m[1])
		}
	}
}
