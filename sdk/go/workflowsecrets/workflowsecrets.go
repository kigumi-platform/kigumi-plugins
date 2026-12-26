// Package workflowsecrets finds where the secrets a Workflow names in
// spec.secrets are kept, for a run whose steps read them with their own
// access. It holds no value: secrets.v1 has none to give.
//
//	locations, err := workflowsecrets.Locate(ctx, calls, "workflow:default/deploy", e.Spec)
//	var unusable *workflowsecrets.Unusable
//	switch {
//	case errors.As(err, &unusable):
//		// the Workflow has to change, or its SecretStore: err says why
//	case err != nil:
//		// nobody can tell now: don't start the run
//	}
//	params[workflowsecrets.Param] = locations.Param()
package workflowsecrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

const (
	// Capability is what says where secrets are.
	Capability = "secrets.v1"
	// Param is the run param, or variable, a run gets the locations in.
	Param = "KIGUMI_SECRETS"
)

// Locations is where each secret is, by its name in spec.secrets, as
// secrets.v1's Location.
type Locations map[string]map[string]string

// Param is the locations as one JSON object without white space, which
// engines that list a run's params in one line can read back: a space in a
// path is written \u0020.
func (l Locations) Param() string {
	if len(l) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(l) // maps of strings always encode
	var out strings.Builder
	for _, r := range string(b) {
		if unicode.IsSpace(r) {
			fmt.Fprintf(&out, `\u%04x`, r)
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// Unusable is a secret the Workflow can't use as things are. Its text is
// for people, and names the secret as the Workflow does.
type Unusable struct{ Name, Reason string }

func (e *Unusable) Error() string { return "secret " + e.Name + ": " + e.Reason }

// Names are the secrets spec names, sorted.
func Names(spec map[string]any) []string {
	m, _ := spec["secrets"].(map[string]any)
	return slices.Sorted(maps.Keys(m))
}

// Unavailable is what to tell people when Locate fails with anything but an
// Unusable.
func Unavailable(err error) string {
	if errors.Is(err, core.ErrNotInstalled) {
		return "this workflow needs secrets, and no plugin that finds them is installed. Ask an administrator to install the secrets plugin"
	}
	return "couldn't find where this workflow's secrets are kept. Try again"
}

type item struct {
	Name     string            `json:"name"`
	Location map[string]string `json:"location"`
	Reason   string            `json:"reason"`
}

// Locate finds every secret spec, the Workflow ref's, names. It asks as the
// plugin: whoever starts a run makes no difference to what the Workflow's
// owner can use, so check first that they may start it. It answers all of
// them or an error, and doesn't ask when there are none.
func Locate(ctx context.Context, c *core.Client, ref string, spec map[string]any) (Locations, error) {
	names := Names(spec)
	if len(names) == 0 {
		return Locations{}, nil
	}
	var ans struct {
		Items []item `json:"items"`
	}
	if err := c.JSON(ctx, core.Request{Path: core.Path(Capability, "", "/locations?"+url.Values{"entity": {ref}}.Encode())}, &ans); err != nil {
		return nil, err
	}
	out := Locations{}
	for _, name := range names {
		i := slices.IndexFunc(ans.Items, func(it item) bool { return it.Name == name })
		switch {
		case i < 0:
			// The Workflow changed and the provider has yet to read it.
			return nil, fmt.Errorf("%w: no answer for secret %s yet", core.ErrUnavailable, name)
		case len(ans.Items[i].Location) == 0:
			reason := ans.Items[i].Reason
			if reason == "" {
				reason = "it can't be used"
			}
			return nil, &Unusable{name, reason}
		}
		out[name] = ans.Items[i].Location
	}
	return out, nil
}
