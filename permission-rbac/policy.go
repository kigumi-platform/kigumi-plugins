package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const (
	apiVersion      = "rbac.kigumi/v1"
	maxInheritDepth = 10
)

// Problem is a file or document that could not be loaded cleanly.
type Problem struct {
	Source  string `json:"source"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// Meta is what every document carries, plus where it came from.
type Meta struct {
	Name        string
	Description string
	Source      string
	Line        int
}

// Selector scopes a binding or rule to resources. All present fields must match
// (AND); values within a field are alternatives (OR). Kinds are lowercased.
type Selector struct {
	Types      []string
	Refs       []string
	Kinds      []string
	Namespaces []string
}

// Role is a named set of permission patterns.
type Role struct {
	Meta
	Permissions []string
}

// RoleBinding grants a role to subjects, optionally scoped and conditional.
// When is the raw CEL source (kept for display); WhenProg is its compiled form,
// nil when there is no condition.
type RoleBinding struct {
	Meta
	Role         string
	Subjects     []string   // full refs (kind lowercased) or "*", the plugins' among them
	Plugins      []string   // the plugins it names, as written
	InheritDepth int        // levels of descendant groups a group subject also covers
	Expanded     *expansion // set by expandInherited before the set is published
	Resources    *Selector
	When         string
	WhenLine     int
	WhenProg     cel.Program
	Timed        bool // When depends on the time
}

// Rule is one allow or deny statement of a Policy.
type Rule struct {
	Line         int
	Effect       string   // "allow" or "deny"
	Subjects     []string // the plugins' among them
	Plugins      []string
	InheritDepth int
	Expanded     *expansion
	Permissions  []string
	Resources    *Selector
	When         string
	WhenLine     int
	WhenProg     cel.Program
	Timed        bool // When depends on the time
}

// Policy is an ordered list of rules.
type Policy struct {
	Meta
	Rules []*Rule
}

// PolicySet is an immutable snapshot of all loaded policy documents.
type PolicySet struct {
	Roles    map[string]*Role
	Bindings []*RoleBinding
	Policies []*Policy
	// usesOwner is whether a condition reads ownerDepth, which needs the
	// group hierarchy; parents maps each group to its parent groups, set by
	// expandInherited.
	usesOwner bool
	parents   map[string][]string
	// feedsUsed are the feeds whose functions a condition calls; feedRefs
	// are the entities conditions name as literals, and feedData is what the
	// catalog has of each, set by use.
	feedsUsed map[*feed]bool
	feedRefs  []feedRef
	feedData  map[*feed]feedSet
	// reads is what conditions read of a resource's attributes.
	reads reads
	// clock is the time of a check; time.Now when nil.
	clock func() time.Time
}

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	yamlLine = regexp.MustCompile(`line (\d+)`)
)

// Allowed keys per mapping, for unknown-field detection.
var (
	topKeys      = []string{"apiVersion", "kind", "metadata", "spec"}
	metaKeys     = []string{"name", "description"}
	roleKeys     = []string{"permissions"}
	bindingKeys  = []string{"role", "subjects", "plugins", "inheritDepth", "resources", "when"}
	policyKeys   = []string{"rules"}
	ruleKeys     = []string{"effect", "subjects", "plugins", "inheritDepth", "permissions", "resources", "when"}
	selectorKeys = []string{"types", "refs", "kinds", "namespaces"}
)

// ParseDocuments decodes and validates every YAML document in data. It returns
// *Role, *RoleBinding and *Policy values in order; invalid documents are
// reported as problems and omitted.
func ParseDocuments(source string, data []byte) ([]any, []Problem) {
	var docs []any
	var probs []Problem
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			line := 0
			if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
				line, _ = strconv.Atoi(m[1])
			}
			probs = append(probs, Problem{source, line, "invalid YAML: " + strings.TrimPrefix(err.Error(), "yaml: ")})
			break // the decoder cannot resync after a syntax error
		}
		if n.Kind != yaml.DocumentNode || len(n.Content) == 0 {
			continue
		}
		root := n.Content[0]
		if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
			continue // empty document
		}
		v := &validator{source: source}
		doc := v.document(root)
		if len(v.probs) > 0 {
			probs = append(probs, v.probs...)
			continue
		}
		docs = append(docs, doc)
	}
	return docs, probs
}

// Build assembles documents into a PolicySet, checking names are unique per
// kind and bindings reference existing roles.
func Build(docs []any) (*PolicySet, []Problem) {
	set := &PolicySet{Roles: map[string]*Role{}}
	var probs []Problem
	seen := map[string]bool{}
	dup := func(kind string, m Meta) bool {
		key := kind + "/" + m.Name
		if seen[key] {
			probs = append(probs, Problem{m.Source, m.Line, fmt.Sprintf("duplicate %s name %q", kind, m.Name)})
			return true
		}
		seen[key] = true
		return false
	}
	for _, d := range docs {
		switch d := d.(type) {
		case *Role:
			if !dup("Role", d.Meta) {
				set.Roles[d.Name] = d
			}
		case *RoleBinding:
			if !dup("RoleBinding", d.Meta) {
				set.Bindings = append(set.Bindings, d)
			}
		case *Policy:
			if !dup("Policy", d.Meta) {
				set.Policies = append(set.Policies, d)
			}
		}
	}
	for _, b := range set.Bindings {
		if _, ok := set.Roles[b.Role]; !ok {
			probs = append(probs, Problem{b.Source, b.Line, fmt.Sprintf("RoleBinding %q references missing role %q", b.Name, b.Role)})
		}
	}
	set.reads.add([]string{"metadata", "access"}) // what a resource grants itself
	compile := func(m Meta, what, src string, line int) (cel.Program, bool) {
		if strings.TrimSpace(src) == "" {
			return nil, false
		}
		prog, uses, err := compileWhen(src)
		set.usesOwner = set.usesOwner || uses.owner
		set.reads.addAll(uses.reads)
		for _, f := range uses.feeds {
			if set.feedsUsed == nil {
				set.feedsUsed = map[*feed]bool{}
			}
			set.feedsUsed[f] = true
		}
		for _, r := range uses.refs {
			r.where = Problem{Source: m.Source, Line: line, Message: what}
			set.feedRefs = append(set.feedRefs, r)
		}
		if err != nil {
			probs = append(probs, Problem{m.Source, line, fmt.Sprintf("%s: invalid when: %v", what, err)})
		}
		return prog, uses.timed
	}
	for _, b := range set.Bindings {
		set.reads.addSelector(b.Resources)
		b.WhenProg, b.Timed = compile(b.Meta, fmt.Sprintf("RoleBinding %q", b.Name), b.When, b.WhenLine)
	}
	for _, p := range set.Policies {
		for i, r := range p.Rules {
			set.reads.addSelector(r.Resources)
			r.WhenProg, r.Timed = compile(p.Meta, fmt.Sprintf("Policy %q rule %d", p.Name, i), r.When, r.WhenLine)
		}
	}
	sortProblems(probs)
	return set, probs
}

func sortProblems(p []Problem) {
	sort.SliceStable(p, func(i, j int) bool {
		if p[i].Source != p[j].Source {
			return p[i].Source < p[j].Source
		}
		return p[i].Line < p[j].Line
	})
}

// validator collects problems for one document.
type validator struct {
	source string
	probs  []Problem
}

func (v *validator) add(line int, format string, args ...any) {
	v.probs = append(v.probs, Problem{v.source, line, fmt.Sprintf(format, args...)})
}

// mapping returns n as a mapping node, or reports a problem.
func (v *validator) mapping(n *yaml.Node, what string) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		v.add(n.Line, "%s must be a mapping", what)
		return nil
	}
	return n
}

// checkKeys reports keys of m outside allowed, and returns key to value nodes.
func (v *validator) checkKeys(m *yaml.Node, allowed []string, where string) map[string]*yaml.Node {
	fields := map[string]*yaml.Node{}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, val := m.Content[i], m.Content[i+1]
		ok := false
		for _, a := range allowed {
			if a == k.Value {
				ok = true
			}
		}
		if !ok {
			v.add(k.Line, "unknown field %q in %s", k.Value, where)
			continue
		}
		if _, dupKey := fields[k.Value]; dupKey {
			v.add(k.Line, "duplicate field %q in %s", k.Value, where)
		}
		fields[k.Value] = val
	}
	return fields
}

func (v *validator) str(n *yaml.Node, what string) (string, bool) {
	if n == nil {
		return "", false
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		v.add(n.Line, "%s must be a string", what)
		return "", false
	}
	return n.Value, true
}

// strList reads a sequence of strings; ok is false when invalid.
func (v *validator) strList(n *yaml.Node, what string) ([]string, bool) {
	if n.Kind != yaml.SequenceNode {
		v.add(n.Line, "%s must be a list", what)
		return nil, false
	}
	var out []string
	ok := true
	for _, it := range n.Content {
		s, good := v.str(it, what+" item")
		if !good {
			ok = false
			continue
		}
		out = append(out, s)
	}
	return out, ok
}

func (v *validator) document(root *yaml.Node) any {
	top := v.mapping(root, "document")
	if top == nil {
		return nil
	}
	f := v.checkKeys(top, topKeys, "document")
	line := root.Line

	if av, ok := f["apiVersion"]; !ok {
		v.add(line, "missing apiVersion (want %s)", apiVersion)
	} else if s, ok := v.str(av, "apiVersion"); ok && s != apiVersion {
		v.add(av.Line, "unsupported apiVersion %q (want %s)", s, apiVersion)
	}

	meta := Meta{Source: v.source, Line: line}
	if mn, ok := f["metadata"]; !ok {
		v.add(line, "missing metadata")
	} else if mm := v.mapping(mn, "metadata"); mm != nil {
		mf := v.checkKeys(mm, metaKeys, "metadata")
		if nn, ok := mf["name"]; !ok {
			v.add(mn.Line, "missing metadata.name")
		} else if s, ok := v.str(nn, "metadata.name"); ok {
			if !nameRE.MatchString(s) {
				v.add(nn.Line, "invalid metadata.name %q (want %s)", s, nameRE)
			}
			meta.Name = s
		}
		if dn, ok := mf["description"]; ok {
			meta.Description, _ = v.str(dn, "metadata.description")
		}
	}

	kn, ok := f["kind"]
	if !ok {
		v.add(line, "missing kind")
		return nil
	}
	kind, ok := v.str(kn, "kind")
	if !ok {
		return nil
	}
	specNode, hasSpec := f["spec"]
	var spec *yaml.Node
	switch kind {
	case "Role", "RoleBinding", "Policy":
		if !hasSpec {
			v.add(line, "missing spec")
		} else {
			spec = v.mapping(specNode, "spec")
		}
	default:
		v.add(kn.Line, "unknown kind %q (want Role, RoleBinding or Policy)", kind)
		return nil
	}
	if spec == nil {
		return nil
	}
	switch kind {
	case "Role":
		return v.role(meta, spec)
	case "RoleBinding":
		return v.binding(meta, spec)
	default:
		return v.policy(meta, spec)
	}
}

// patterns validates a permission pattern list. allowEmpty permits an absent or
// empty list (roles may be pure handles for resource-side grants).
func (v *validator) patterns(f map[string]*yaml.Node, key string, parent *yaml.Node, what string, allowEmpty bool) []string {
	n, ok := f[key]
	if !ok {
		if !allowEmpty {
			v.add(parent.Line, "%s: missing %s", what, key)
		}
		return nil
	}
	list, ok := v.strList(n, what+" "+key)
	if !ok {
		return nil
	}
	if len(list) == 0 && !allowEmpty {
		v.add(n.Line, "%s: %s must not be empty", what, key)
	}
	for i, p := range list {
		if !ValidPattern(p) {
			v.add(n.Content[i].Line, "invalid permission pattern %q", p)
		}
	}
	return list
}

// subjects validates subject refs and expands them to full refs, as the
// catalog expands a ref field's (a ref without a kind is a group's), and
// adds the plugins named in plugins as plugin:default/<name>, the subject
// core makes a plugin's calls for no user as. "*" is everyone signed in.
// Subjects or plugins are required, so a forgotten list never means
// everyone.
func (v *validator) subjects(f map[string]*yaml.Node, parent *yaml.Node, what string) (subjects, plugins []string) {
	if pn, ok := f["plugins"]; ok {
		if list, ok := v.strList(pn, what+" plugins"); ok {
			if len(list) == 0 {
				v.add(pn.Line, "%s: plugins must not be empty", what)
			}
			for i, p := range list {
				if p != "*" && !nameRE.MatchString(p) {
					v.add(pn.Content[i].Line, "invalid plugin %q (want a plugin's name in kigumi.yml, such as docs, or * for every plugin)", p)
					continue
				}
				plugins = append(plugins, p)
			}
		}
	}
	n, ok := f["subjects"]
	if !ok {
		if plugins == nil {
			v.add(parent.Line, "%s: missing subjects (\"*\" for everyone signed in) or plugins", what)
		}
		return pluginSubjects(nil, plugins), plugins
	}
	return pluginSubjects(v.subjectRefs(n, what), plugins), plugins
}

// pluginSubjects is subjects with plugins' subjects added; "*", every
// plugin, is plugin:*.
func pluginSubjects(subjects, plugins []string) []string {
	for _, p := range plugins {
		subjects = append(subjects, "plugin:default/"+p)
	}
	return subjects
}

func (v *validator) subjectRefs(n *yaml.Node, what string) []string {
	list, ok := v.strList(n, what+" subjects")
	if !ok {
		return nil
	}
	if len(list) == 0 {
		v.add(n.Line, "%s: subjects must not be empty", what)
	}
	for i, s := range list {
		if s == "*" {
			continue
		}
		ref, err := catalogspec.ParseRef(s, "group")
		if err != nil || !strings.HasPrefix(ref, "group:") && !strings.HasPrefix(ref, "user:") && !strings.HasPrefix(ref, "serviceaccount:") {
			v.add(n.Content[i].Line, "invalid subject %q (want a group, user or service account ref, such as group:default/dev, user:default/alice or serviceaccount:default/deploy-bot, or *)", s)
			continue
		}
		list[i] = ref
	}
	return list
}

// inheritDepth reads the optional inherit depth; absent is 0.
func (v *validator) inheritDepth(f map[string]*yaml.Node, what string) int {
	n, ok := f["inheritDepth"]
	if !ok {
		return 0
	}
	d, err := strconv.Atoi(n.Value)
	if n.Kind != yaml.ScalarNode || n.Tag != "!!int" || err != nil || d < 0 || d > maxInheritDepth {
		v.add(n.Line, "%s: inheritDepth must be an integer from 0 to %d", what, maxInheritDepth)
		return 0
	}
	return d
}

func (v *validator) selector(n *yaml.Node, what string) *Selector {
	m := v.mapping(n, what)
	if m == nil {
		return nil
	}
	f := v.checkKeys(m, selectorKeys, what)
	sel := &Selector{}
	for key, dst := range map[string]*[]string{"types": &sel.Types, "refs": &sel.Refs, "kinds": &sel.Kinds, "namespaces": &sel.Namespaces} {
		fn, ok := f[key]
		if !ok {
			continue
		}
		list, ok := v.strList(fn, what+" "+key)
		if !ok {
			continue
		}
		if len(list) == 0 {
			v.add(fn.Line, "%s: %s must not be empty", what, key)
		}
		for i, s := range list {
			if s == "" {
				v.add(fn.Line, "%s: %s contains an empty value", what, key)
			}
			if key == "kinds" {
				list[i] = strings.ToLower(s)
				// component.kigumi is the built-in kind's ref, component.
				if k, ok := strings.CutSuffix(list[i], "."+catalogspec.CoreGroup); ok {
					if _, builtIn := catalogspec.KindOf(k); builtIn {
						list[i] = k
					}
				}
				// A selector matches kind refs exactly: a bare name that is
				// not a built-in kind's would match nothing, silently.
				if _, builtIn := catalogspec.KindOf(s); s != "" && !builtIn && !strings.Contains(s, ".") {
					v.add(fn.Line, "%s: kinds: %q is not a built-in kind: name it with its group, such as policy.rbac.kigumi", what, s)
				}
			}
		}
		*dst = list
	}
	return sel
}

// when reads the optional CEL condition and the line it is on.
func (v *validator) when(f map[string]*yaml.Node) (string, int) {
	n, ok := f["when"]
	if !ok {
		return "", 0
	}
	s, _ := v.str(n, "when")
	return s, n.Line
}

func (v *validator) role(meta Meta, spec *yaml.Node) any {
	f := v.checkKeys(spec, roleKeys, "Role spec")
	r := &Role{Meta: meta}
	r.Permissions = v.patterns(f, "permissions", spec, "Role", true)
	return r
}

func (v *validator) binding(meta Meta, spec *yaml.Node) any {
	f := v.checkKeys(spec, bindingKeys, "RoleBinding spec")
	b := &RoleBinding{Meta: meta}
	if rn, ok := f["role"]; !ok {
		v.add(spec.Line, "RoleBinding: missing role")
	} else if s, ok := v.str(rn, "role"); ok {
		if s == "" {
			v.add(rn.Line, "RoleBinding: role must not be empty")
		}
		b.Role = s
	}
	b.Subjects, b.Plugins = v.subjects(f, spec, "RoleBinding")
	b.InheritDepth = v.inheritDepth(f, "RoleBinding")
	if rn, ok := f["resources"]; ok {
		b.Resources = v.selector(rn, "resources")
	}
	b.When, b.WhenLine = v.when(f)
	return b
}

func (v *validator) policy(meta Meta, spec *yaml.Node) any {
	f := v.checkKeys(spec, policyKeys, "Policy spec")
	p := &Policy{Meta: meta}
	rn, ok := f["rules"]
	if !ok {
		v.add(spec.Line, "Policy: missing rules")
		return p
	}
	if rn.Kind != yaml.SequenceNode {
		v.add(rn.Line, "rules must be a list")
		return p
	}
	if len(rn.Content) == 0 {
		v.add(rn.Line, "Policy: rules must not be empty")
	}
	for i, item := range rn.Content {
		what := fmt.Sprintf("rule %d", i)
		m := v.mapping(item, what)
		if m == nil {
			continue
		}
		rf := v.checkKeys(m, ruleKeys, what)
		r := &Rule{Line: item.Line}
		if en, ok := rf["effect"]; !ok {
			v.add(item.Line, "%s: missing effect", what)
		} else if s, ok := v.str(en, "effect"); ok {
			if s != "allow" && s != "deny" {
				v.add(en.Line, "%s: invalid effect %q (want allow or deny)", what, s)
			}
			r.Effect = s
		}
		r.Subjects, r.Plugins = v.subjects(rf, m, what)
		r.InheritDepth = v.inheritDepth(rf, what)
		r.Permissions = v.patterns(rf, "permissions", m, what, false)
		if sn, ok := rf["resources"]; ok {
			r.Resources = v.selector(sn, what+" resources")
		}
		r.When, r.WhenLine = v.when(rf)
		p.Rules = append(p.Rules, r)
	}
	return p
}
