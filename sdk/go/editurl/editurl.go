// Package editurl expands the edit link patterns a source is configured
// with, such as https://github.com/acme/catalog/edit/{branch}/{path}, into
// the page where one of its files is edited.
package editurl

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// MaxLen bounds a pattern, and so what it expands to for a short path.
const MaxLen = 2048

var placeholderRE = regexp.MustCompile(`\{([^{}]*)\}`)

// Pattern is a checked edit link pattern.
type Pattern struct {
	raw string
}

// Parse checks a pattern: an absolute http or https URL without a user name
// or password, with {path} in it, and no placeholder but {path} and those
// allowed, all after the host.
func Parse(s string, allowed ...string) (*Pattern, error) {
	if len(s) > MaxLen {
		return nil, fmt.Errorf("is longer than %d characters", MaxLen)
	}
	hasPath := false
	for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
		switch name := m[1]; {
		case name == "path":
			hasPath = true
		case !slices.Contains(allowed, name):
			want := "{path}"
			for _, a := range allowed {
				want += ", {" + a + "}"
			}
			return nil, fmt.Errorf("has an unknown placeholder {%s}: want %s", name, want)
		}
	}
	if !hasPath {
		return nil, errors.New("must contain {path}")
	}
	u, err := url.Parse(placeholderRE.ReplaceAllString(s, "x"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("must be an http or https URL, such as https://github.com/acme/catalog/edit/main/{path}")
	}
	if u.User != nil {
		return nil, errors.New("must not hold a user name or password")
	}
	// Placeholders fill in the path or query, never the host.
	rest := s[len(u.Scheme)+len("://"):]
	if slash := strings.IndexAny(rest, "/?#"); slash < 0 || strings.Contains(rest[:slash], "{") {
		return nil, errors.New("must have its placeholders after the host")
	}
	return &Pattern{raw: s}, nil
}

// String is the pattern as written.
func (p *Pattern) String() string { return p.raw }

// Expand fills the pattern in: {path} with path, a slash-separated path, and
// each other placeholder with its value in vals. Values keep their slashes
// and have everything else but letters, digits and -._~ escaped, so they are
// safe in a URL's path and query alike.
func (p *Pattern) Expand(path string, vals map[string]string) string {
	return placeholderRE.ReplaceAllStringFunc(p.raw, func(m string) string {
		name := m[1 : len(m)-1]
		if name == "path" {
			return escape(strings.TrimPrefix(path, "/"))
		}
		return escape(vals[name])
	})
}

// Bind fills in every placeholder but {path}, and puts prefix, a folder
// such as "docs/", before {path}: a pattern for the files below that folder,
// which a caller expands with Parse and Expand.
func (p *Pattern) Bind(prefix string, vals map[string]string) string {
	return placeholderRE.ReplaceAllStringFunc(p.raw, func(m string) string {
		name := m[1 : len(m)-1]
		if name == "path" {
			return escape(strings.TrimPrefix(prefix, "/")) + "{path}"
		}
		return escape(vals[name])
	})
}

func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '/', c == '-', c == '.', c == '_', c == '~',
			'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
