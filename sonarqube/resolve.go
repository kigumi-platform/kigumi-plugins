package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
)

// annotationPrefix and the plugin's name are the annotation with the project
// of an entity its rule does not fit (kigumi's entity.yml).
const annotationPrefix = "kigumi/project."

// refRE is a full entity ref, kind:namespace/name.
var refRE = regexp.MustCompile(`^[a-z][a-z0-9.]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

// target is the project that has an entity's code, by its rule.
type target struct {
	server *sonarServer
	key    string
	// allowed is false for a project of somebody else. It is never asked
	// for, and answered as one that isn't there.
	allowed   bool
	annotated bool
}

func (t *target) same(o *target) bool {
	return t == nil && o == nil || t != nil && o != nil && *t == *o
}

func entityOf(full json.RawMessage) (*entitytemplate.Entity, error) {
	e := &entitytemplate.Entity{}
	if err := json.Unmarshal(full, e); err != nil {
		return nil, err
	}
	return e, nil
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

func (s *server) annotation(e *entitytemplate.Entity) string {
	return strings.TrimSpace(e.Metadata.Annotations[annotationPrefix+s.name])
}

// target is what r makes of e, nil when it gives no project, and then why.
func (s *server) target(st *settings, r *rule, e *entitytemplate.Entity) (*target, string) {
	t := &target{}
	if r.server == nil {
		t.server = st.servers[st.order[0]]
	} else {
		id, _ := r.server.Expand(e, nil)
		t.server = st.servers[id]
	}
	if t.server == nil {
		return nil, "No SonarQube is set up for this entity. Ask your platform team."
	}
	t.key = s.annotation(e)
	if t.annotated = t.key != ""; !t.annotated {
		key, ok := r.project.Expand(e, nil)
		if !ok {
			return nil, "A field that names its project is empty: " + strings.Join(r.project.Fields(), ", ") + "."
		}
		t.key = key
	}
	if !projectRE.MatchString(t.key) {
		return nil, "This is no project key. Copy it from the project's page in SonarQube."
	}
	for _, l := range r.limits {
		// A * the entity brings is no pattern: only the rule's own is.
		if v, ok := l.Expand(e, nil); ok && strings.Count(v, "*") == strings.Count(l.String(), "*") && glob.Match(v, t.key) {
			t.allowed = true
		}
	}
	return t, ""
}

// look is what is held of t's project.
func (t *target) look() held {
	if !t.allowed {
		return held{tried: true, missing: true}
	}
	return t.server.look(t.key)
}

// notFound is for people: one text for a project that isn't there and for
// one the entity may not show. Which it is would tell what other teams have.
func (t *target) notFound() string {
	return t.server.title + " has no project " + clip(t.key, 200) + " that this entity can show."
}

// resolve reads the entity as the plugin does and finds its project. ok is
// false when no rule selects it, or the plugin can't read it.
func (s *server) resolve(ctx context.Context, st *settings, ref string) (t *target, why string, ok bool, err error) {
	full, err := s.catalog().ReadAsPlugin(ctx, ref)
	if isGone(err) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	r, err := s.ruleFor(ctx, st, full)
	if err != nil || r == nil {
		return nil, "", false, err
	}
	e, err := entityOf(full)
	if err != nil {
		return nil, "", false, err
	}
	t, why = s.target(st, r, e)
	return t, why, true, nil
}

func isGone(err error) bool { return errors.Is(err, catalog.ErrNotFound) }
