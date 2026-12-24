package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Matching ties an event to the catalog entity it is about, as the
// sender: an entity the sender may not read is no match, so the answer
// never tells it is there. In order: the entity the event names, the
// Repository its repository URL names, the oci Repository its artifact's
// purl names, then the configured rules.

// matchRule is one of the configured rules: when its when is true for an
// event, the event is about the entity its entity names.
type matchRule struct {
	When, Entity string
	when, entity cel.Program
}

const maxRules = 50

// ruleEnv is the rules' expressions: the CDEvent as sent, and its
// cdevents.v1 type.
var ruleEnv = mustEnv(cel.Variable("event", cel.MapType(cel.StringType, cel.DynType)), cel.Variable("type", cel.StringType))

func mustEnv(vars ...cel.EnvOption) *cel.Env {
	env, err := cel.NewEnv(append(celx.Options(), vars...)...)
	if err != nil {
		panic("event-intake: building CEL environment: " + err.Error())
	}
	return env
}

// compile compiles src in env, which must give out. tier and within are
// not offered: they need the catalog's hierarchy, which an expression
// here has not.
func compile(env *cel.Env, src string, out *cel.Type) (cel.Program, error) {
	if len(src) > 2000 {
		return nil, errors.New("at most 2000 characters")
	}
	checked, iss := env.Compile(src)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	if t := checked.OutputType(); !t.IsAssignableType(out) && !t.IsAssignableType(cel.DynType) {
		return nil, fmt.Errorf("must give a %s, not %s", out, t)
	}
	var late string
	ast.PreOrderVisit(checked.NativeRep().Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if e.Kind() == ast.CallKind {
			if f := e.AsCall().FunctionName(); f == celx.TierFn || f == celx.WithinFn {
				late = f
			}
		}
	}))
	if late != "" {
		return nil, fmt.Errorf("%s isn't available here: write the entity's ref", late)
	}
	return env.Program(checked, cel.CostLimit(celx.CostLimit))
}

func (r *matchRule) compile() error {
	var err error
	if r.When != "" {
		if r.when, err = compile(ruleEnv, r.When, cel.BoolType); err != nil {
			return fmt.Errorf("when: %v", err)
		}
	}
	if r.Entity == "" {
		return errors.New("entity is required")
	}
	if r.entity, err = compile(ruleEnv, r.Entity, cel.StringType); err != nil {
		return fmt.Errorf("entity: %v", err)
	}
	return nil
}

// errRetry is matching that can't be told now, such as while the catalog
// has not read every source: the sender is asked to try again.
type errRetry struct{ err error }

func (e *errRetry) Error() string { return e.err.Error() }

// match answers the entity e is about, as a full ref, or why it is about
// none (statusUnmatched with a message), or an *errRetry.
func (s *server) match(ctx context.Context, c *config, e *cdevent, typ, identity string) (ref, msg string, err error) {
	read := func(raw string, from string) (string, string, error) {
		r := celx.NormalizeRef(strings.TrimSpace(raw), "component")
		if strings.Count(r, ":") != 1 || !strings.Contains(r, "/") {
			return "", fmt.Sprintf("%s %q isn't an entity ref, such as component:default/receipts", from, clip(raw, 128)), nil
		}
		b, err := s.catalog.ReadAs(ctx, r, identity)
		switch {
		case errors.Is(err, catalog.ErrNotFound):
			return "", fmt.Sprintf("%s names %s, which isn't in the catalog or the sender can't read", from, r), nil
		case err != nil:
			return "", "", &errRetry{err}
		}
		return canonical(b, r), "", nil
	}
	if r := e.customEntity(); r != "" {
		return read(r, cmpOr(e.entityFrom, "customData.kigumiEntity"))
	}
	d := e.data("", "")
	for _, u := range []string{repoURL(d.Repository), purlURL(d.ArtifactID)} {
		if u == "" {
			continue
		}
		ref, msg, err := s.lookup(ctx, u, identity)
		if ref != "" || err != nil {
			return ref, msg, err
		}
		if msg != "" {
			return "", msg, nil
		}
	}
	for i, r := range c.Rules {
		vars := map[string]any{"event": e.raw, "type": typ}
		if r.when != nil {
			out, _, err := r.when.ContextEval(ctx, vars)
			if err != nil {
				continue // a field the event hasn't: the rule doesn't apply
			}
			if ok, _ := out.Value().(bool); !ok {
				continue
			}
		}
		out, _, err := r.entity.ContextEval(ctx, vars)
		if err != nil {
			continue
		}
		if v, _ := out.Value().(string); v != "" {
			return read(v, fmt.Sprintf("rules[%d]", i))
		}
	}
	return "", "the event names no entity (customData.kigumiEntity), no Repository's URL and no artifact a Repository has, and no rule matches it", nil
}

// lookup answers the one Repository not archived that u names.
func (s *server) lookup(ctx context.Context, u, identity string) (ref, msg string, err error) {
	lk, err := s.catalog.LookupRepository(ctx, u, nil, identity)
	if err != nil {
		var ce *catalog.Error
		if errors.As(err, &ce) && ce.Status == 400 {
			return "", "", nil // not a URL the catalog reads
		}
		return "", "", &errRetry{err}
	}
	var refs []string
	for _, raw := range lk.Repositories {
		var r struct {
			Metadata struct{ Namespace, Name string }
			Spec     struct{ Lifecycle string }
		}
		if json.Unmarshal(raw, &r) == nil && r.Spec.Lifecycle != "archived" {
			refs = append(refs, "repository:"+r.Metadata.Namespace+"/"+r.Metadata.Name)
		}
	}
	switch {
	case len(refs) == 1:
		return refs[0], "", nil
	case len(refs) > 1:
		return "", fmt.Sprintf("%s is the URL of %d Repositories: name the entity in customData.kigumiEntity", redact(u), len(refs)), nil
	case !lk.Complete:
		return "", "", &errRetry{errors.New("the catalog hasn't read every source yet")}
	}
	return "", "", nil
}

// canonical is the ref of an entity as read, else ref.
func canonical(b json.RawMessage, ref string) string {
	var e struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct{ Namespace, Name string }
	}
	if json.Unmarshal(b, &e) != nil || e.Kind == "" || e.Metadata.Name == "" {
		return ref
	}
	return catalogspec.KindRefOf(e.APIVersion, e.Kind) + ":" + cmpOr(e.Metadata.Namespace, "default") + "/" + e.Metadata.Name
}

// repoURL is a repository field that is a URL the catalog can look up.
func repoURL(s string) string {
	if strings.Contains(s, "://") || strings.HasPrefix(s, "git@") {
		return s
	}
	return ""
}

// purlURL is the oci:// URL of an image's purl, for oci Repositories:
// pkg:oci/receipts@sha256:…?repository_url=ghcr.io/acme/receipts, or
// pkg:docker/acme/receipts@1.2 on Docker Hub. "" for other purls.
func purlURL(p string) string {
	rest, ok := strings.CutPrefix(p, "pkg:")
	if !ok {
		return ""
	}
	rest, query, _ := strings.Cut(rest, "?")
	rest, _, _ = strings.Cut(rest, "#")
	typ, path, ok := strings.Cut(rest, "/")
	if !ok {
		return ""
	}
	path, _, _ = strings.Cut(path, "@")
	q, _ := url.ParseQuery(query)
	switch typ {
	case "oci":
		if r := q.Get("repository_url"); r != "" && !strings.Contains(r, "://") {
			return "oci://" + strings.TrimSuffix(r, "/")
		}
	case "docker":
		host := cmpOr(q.Get("repository_url"), "docker.io")
		if !strings.Contains(path, "/") {
			path = "library/" + path
		}
		if !strings.Contains(host, "://") {
			return "oci://" + strings.TrimSuffix(host, "/") + "/" + path
		}
	}
	return ""
}

// redact is a URL without its credentials or query.
func redact(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return "the repository URL"
	}
	return p.Scheme + "://" + p.Host + p.Path
}
