package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

// annotationPrefix and the plugin's name are the annotation with the
// Application of an entity its rule does not fit (kigumi's entity.yml).
const annotationPrefix = "kigumi/app."

// appRE is an Application's name, with its namespace in front or not.
var appRE = regexp.MustCompile(`^(?:([a-z0-9][a-z0-9-]{0,62})/)?([a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?)$`)

// refRE is a full entity ref, kind:namespace/name.
var refRE = regexp.MustCompile(`^[a-z][a-z0-9.]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

// target is the Application an entity is deployed as, by its rule.
type target struct {
	server    *argoServer
	namespace string // "" for any
	name      string
	projects  []string // patterns: one of them takes the Application's project
	naming    naming
	// annotated says the entity's annotation names it.
	annotated bool
}

// How looking up a target went; also the metric's results.
const (
	found     = "found"
	missing   = "missing"   // none of the name in a project the entity may show
	ambiguous = "ambiguous" // several, in different namespaces
	unmatched = "unmatched" // the rule gives no Application: a field without a value, or a server that is not configured
)

// entityOf reads an entity as its rule does, with its relations.
func entityOf(full json.RawMessage) (*entitytemplate.Entity, error) {
	e := &entitytemplate.Entity{}
	if err := json.Unmarshal(full, e); err != nil {
		return nil, err
	}
	return e, nil
}

// related are the refs of e's relations of type t, lowercase.
func related(e *entitytemplate.Entity, t string) []string {
	var out []string
	for _, r := range e.Relations {
		if ref := strings.ToLower(r.TargetRef); r.Type == t && refRE.MatchString(ref) {
			out = append(out, ref)
		}
	}
	return out
}

// ruleFor is the first rule that selects the entity, nil for none. The
// catalog is asked, as the plugin, what the entity itself does not say.
func (s *server) ruleFor(ctx context.Context, st *settings, full json.RawMessage) (*rule, error) {
	e, err := entitymatch.FromJSON(full)
	if err != nil {
		return nil, err
	}
	for i := range st.rules {
		ok, err := s.catalog().Selects(ctx, st.rules[i].match, e)
		if err != nil {
			return nil, err
		}
		if ok {
			return &st.rules[i], nil
		}
	}
	return nil, nil
}

// target is what r makes of e, nil when it gives no Application.
func (s *server) target(st *settings, r *rule, e *entitytemplate.Entity) *target {
	t := &target{}
	if r.server == nil {
		t.server = st.servers[st.order[0]]
	} else {
		id, _ := r.server.Expand(e, nil)
		t.server = st.servers[id]
	}
	if t.server == nil {
		return nil
	}
	name := strings.TrimSpace(e.Metadata.Annotations[annotationPrefix+s.name])
	if t.annotated = name != ""; !t.annotated {
		name, _ = r.app.Expand(e, nil)
	}
	m := appRE.FindStringSubmatch(name)
	if m == nil {
		return nil
	}
	t.namespace, t.name = m[1], m[2]
	for _, p := range r.projects {
		// A * the entity brings is no pattern: only the rule's own is.
		if v, ok := p.Expand(e, nil); ok && strings.Count(v, "*") == strings.Count(p.String(), "*") {
			t.projects = append(t.projects, v)
		}
	}
	t.naming = naming{from: r.version, names: []string{strings.ToLower(e.Metadata.Name), t.name}}
	for _, c := range related(e, "instanceOf") {
		t.naming.names = append(t.naming.names, c[strings.LastIndexByte(c, '/')+1:])
	}
	if r.image != nil {
		// Without a value for it, no image is taken for the entity's.
		v, ok := r.image.Expand(e, nil)
		if !ok {
			v = "\x00"
		}
		t.naming.image = v
	}
	return t
}

// find is the Application t names, and how looking it up went.
func (t *target) find() (*application, string) {
	if t == nil {
		return nil, unmatched
	}
	switch apps := t.server.named(t.namespace, t.name, t.projects); len(apps) {
	case 0:
		return nil, missing
	case 1:
		return apps[0], found
	default:
		return nil, ambiguous
	}
}

// condition tells an entity's readers how its annotation does. One name for
// an Application that is not there and one it may not show: which it is
// would tell what other teams have. The log says it.
func (t *target) condition(name, how string) catalog.Condition {
	c := catalog.Condition{Type: catalog.ConditionReady, Status: "False", Severity: catalog.SeverityWarning}
	switch how {
	case found:
		return catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "ApplicationFound", Message: "Its deployments come from the application " + name + "."}
	case ambiguous:
		c.Reason, c.Message = "SeveralApplications", "Several applications are called "+name+". Put the namespace in front: <namespace>/"+name+"."
	case missing:
		c.Reason, c.Message = "ApplicationNotFound", "No application "+name+" was found that this entity can show. Check the name, and ask your platform team which projects are allowed."
	default:
		c.Reason, c.Message = "ApplicationInvalid", "The annotation has no valid application name. Write <name> or <namespace>/<name>."
		if appRE.MatchString(name) {
			c.Reason, c.Message = "ServerNotFound", "No Argo CD is set up for this entity. Ask your platform team."
		}
	}
	return c
}

func isGone(err error) bool { return errors.Is(err, catalog.ErrNotFound) }

func addNew(list []string, more ...string) []string {
	for _, m := range more {
		if !slices.Contains(list, m) {
			list = append(list, m)
		}
	}
	return list
}
