package editurl

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, s := range []string{
		"https://github.com/acme/catalog/edit/{branch}/{path}",
		"https://gitlab.acme.io/platform/catalog/-/edit/{branch}/{path}",
		"https://dev.azure.com/acme/p/_git/catalog?path=/{path}&version=GB{branch}",
		"http://git.local:3000/acme/catalog/_edit/{branch}/{path}#L{line}",
	} {
		if _, err := Parse(s, "branch", "line"); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for s, want := range map[string]string{
		"https://github.com/acme/catalog/edit/main/":                   "must contain {path}",
		"https://github.com/acme/catalog/edit/{ref}/{path}":            "unknown placeholder {ref}",
		"https://github.com/acme/catalog/edit/{branch}/{path}":         "unknown placeholder {branch}", // not allowed here
		"javascript:alert(1)//{path}":                                  "http or https",
		"/edit/{path}":                                                 "http or https",
		"https://u:p@github.com/{path}":                                "user name or password",
		"https://{path}.example.com/x":                                 "after the host",
		"https://github.com" + strings.Repeat("a", MaxLen) + "/{path}": "longer than",
	} {
		_, err := Parse(s, "line")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", s, err, want)
		}
	}
}

func TestBind(t *testing.T) {
	p, _ := Parse("https://github.com/{repo}/edit/{ref}/{path}", "repo", "ref")
	b := p.Bind("docs/a b/", map[string]string{"repo": "acme/pay", "ref": "main"})
	if b != "https://github.com/acme/pay/edit/main/docs/a%20b/{path}" {
		t.Fatalf("%s", b)
	}
	q, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := q.Expand("x.md", nil); got != "https://github.com/acme/pay/edit/main/docs/a%20b/x.md" {
		t.Errorf("%s", got)
	}
	if b := p.Bind("", map[string]string{"repo": "acme/pay", "ref": "main"}); b != "https://github.com/acme/pay/edit/main/{path}" {
		t.Errorf("no prefix: %s", b)
	}
}

func TestExpand(t *testing.T) {
	p, err := Parse("https://dev.azure.com/acme/p/_git/catalog?path=/{path}&version=GB{branch}#L{line}", "branch", "line")
	if err != nil {
		t.Fatal(err)
	}
	got := p.Expand("teams/a b&c?#é.yaml", map[string]string{"branch": "release/1.0", "line": "12"})
	want := "https://dev.azure.com/acme/p/_git/catalog?path=/teams/a%20b%26c%3F%23%C3%A9.yaml&version=GBrelease/1.0#L12"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	p, _ = Parse("https://github.com/acme/catalog/edit/main/{path}")
	if got := p.Expand("/org.yaml", nil); got != "https://github.com/acme/catalog/edit/main/org.yaml" {
		t.Errorf("leading slash: %s", got)
	}
}
