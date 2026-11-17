package main

import (
	"fmt"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

// Labels are entitytemplate templates of an entity's fields, such as
// "{name}" or "{namespace}/{name}". Dagu lowercases label values.

const maxLabelValue = 255

// Dagu's rule for label values, which it lowercases. Anything else, a comma
// or a glob character among them, would change the filter.
var labelValueRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_./-]*$`)

type label struct {
	key  string
	tmpl *entitytemplate.Template
}

// entity is a catalog entity, what the templates read of it.
type entity struct {
	entitytemplate.Entity
}

// selector builds the Dagu label filter for e: key=value for each label,
// comma-separated. A label with a field e does not have is left out; with
// none left, ok is false and nothing must be asked, never every run. A
// value Dagu would not take as a label is an error.
func selector(labels []label, e *entity) (sel string, ok bool, err error) {
	var pairs []string
	for _, l := range labels {
		v, ok := l.tmpl.Expand(&e.Entity, nil)
		if !ok {
			continue
		}
		v = strings.ToLower(v)
		if len(v) > maxLabelValue || !labelValueRE.MatchString(v) {
			return "", false, fmt.Errorf("label %s: %q is not a Dagu label value (letters, digits, '_', '.', '/', '-')", l.key, v)
		}
		pairs = append(pairs, l.key+"="+v)
	}
	return strings.Join(pairs, ","), len(pairs) > 0, nil
}
