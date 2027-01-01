package toolprojects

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

var refRE = regexp.MustCompile(`^[a-z][a-z0-9.]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

// IsRef says whether s is a full entity ref, kind:namespace/name.
func IsRef(s string) bool { return refRE.MatchString(s) }

// Target is the project of an entity, by its rule.
type Target struct {
	Server    string // the id
	Title     string // what people call the server
	Project   string
	Annotated bool // the entity names it itself

	// allowed is false for a project of somebody else. It is never asked
	// for, and answered as one that isn't there.
	allowed bool
	// entity has the rule: the one asked about, or what it is an instance of.
	entity string
}

func (t *Target) same(o *Target) bool {
	return t == nil && o == nil || t != nil && o != nil && *t == *o
}

func (t *Target) id() string { return t.Server + "/" + t.Project }

// NotFound is for people: one text for a project that isn't there and for
// one the entity may not show. Which it is would tell what other teams have.
func (t *Target) NotFound() string {
	return t.Title + " has no project " + Clip(t.Project, 200) + " that this entity can show."
}

// Found is what Resolve finds.
type Found struct {
	// Selected is false when no rule selects the entity, or the plugin can't
	// read it: it has nothing to do with the tool.
	Selected bool
	Target   *Target // nil when the rule gives none
	Why      string  // then, for people
	// Rule is the index of the rule, and Entity the entity it selected, as
	// Raw has it from the catalog.
	Rule   int
	Entity *entitytemplate.Entity
	Raw    json.RawMessage
}

func entityOf(full json.RawMessage) (*entitytemplate.Entity, error) {
	e := &entitytemplate.Entity{}
	if err := json.Unmarshal(full, e); err != nil {
		return nil, err
	}
	return e, nil
}

// parentOf is what an instance is one of, "" for another entity.
func parentOf(full json.RawMessage) string {
	var e struct {
		Relations []struct {
			Type      string `json:"type"`
			TargetRef string `json:"targetRef"`
		} `json:"relations"`
	}
	if json.Unmarshal(full, &e) == nil {
		for _, r := range e.Relations {
			if r.Type == "instanceOf" {
				return strings.ToLower(r.TargetRef)
			}
		}
	}
	return ""
}

// ruleFor is the first rule that selects the entity, nil for none. The
// catalog is asked, as the plugin, what the entity itself does not say.
func (p *Projects[T]) ruleFor(ctx context.Context, c *config[T], full json.RawMessage) (*rule, error) {
	e, err := entitymatch.FromJSON(full)
	if err != nil {
		return nil, err
	}
	for i := range c.Rules.list {
		ok, err := p.opts.Catalog().Selects(ctx, c.Rules.list[i].match, e)
		if err != nil {
			return nil, err
		}
		if ok {
			return &c.Rules.list[i], nil
		}
	}
	return nil, nil
}

func (p *Projects[T]) annotation(e *entitytemplate.Entity) string {
	return strings.TrimSpace(e.Metadata.Annotations[annotationPrefix+p.opts.Plugin])
}

// target is what r makes of e, nil when it gives no project, and then why.
func (p *Projects[T]) target(c *config[T], r *rule, ref string, e *entitytemplate.Entity) (*Target, string) {
	t := &Target{entity: ref}
	if r.server == nil {
		t.Server = c.Servers[0].ID
	} else {
		t.Server, _ = r.server.Expand(e, nil)
	}
	v := c.servers[t.Server]
	if v == nil {
		return nil, "No " + p.opts.Tool.Name + " is set up for this entity. Ask your platform team."
	}
	t.Title = v.Title
	t.Project = p.annotation(e)
	if t.Annotated = t.Project != ""; !t.Annotated {
		key, ok := r.project.Expand(e, nil)
		if !ok {
			return nil, "A field that names its project is empty: " + strings.Join(r.project.Fields(), ", ") + "."
		}
		t.Project = key
	}
	if !p.opts.Tool.Project.MatchString(t.Project) {
		return nil, p.opts.Tool.Invalid
	}
	for _, l := range r.limits {
		// A * the entity brings is no pattern: only the rule's own is.
		if v, ok := l.Expand(e, nil); ok && strings.Count(v, "*") == strings.Count(l.String(), "*") && glob.Match(v, t.Project) {
			t.allowed = true
		}
	}
	return t, ""
}

// Known is the project of ref as the index has it, or else as Resolve finds
// it; nil for none. For many entities at once, where one that changed a
// moment ago can still have its old project.
func (p *Projects[T]) Known(ctx context.Context, ref string) (*Target, error) {
	if en := p.get(ref); en != nil {
		return en.target, nil
	}
	found, err := p.Resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	return found.Target, nil
}

// Resolve reads the entity as the plugin does and finds its project. With
// Instances, an instance has the project of what it is one of.
func (p *Projects[T]) Resolve(ctx context.Context, ref string) (*Found, error) {
	c := p.config.Load()
	if c == nil {
		return nil, errors.New("not configured yet")
	}
	full, err := p.opts.Catalog().ReadAsPlugin(ctx, ref)
	if err == nil && p.opts.Instances {
		if parent := parentOf(full); parent != "" {
			ref = parent
			full, err = p.opts.Catalog().ReadAsPlugin(ctx, ref)
		}
	}
	if errors.Is(err, catalog.ErrNotFound) {
		return &Found{}, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := p.ruleFor(ctx, c, full)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return &Found{}, nil
	}
	e, err := entityOf(full)
	if err != nil {
		return nil, err
	}
	out := &Found{Selected: true, Entity: e, Raw: full}
	for i := range c.Rules.list {
		if r == &c.Rules.list[i] {
			out.Rule = i
		}
	}
	out.Target, out.Why = p.target(c, r, ref, e)
	return out, nil
}
