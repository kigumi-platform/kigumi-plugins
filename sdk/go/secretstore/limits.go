package secretstore

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// WholeBackend, as a rule's path, allows every path, and a store without one.
const WholeBackend = "/"

// Rule allows the SecretStores of some owners some places. All of it must
// allow a store: a path of one rule never goes with a role of another.
type Rule struct {
	// Owners are groups, such as payments, team-a/payments or team-a/*; */*
	// is every group.
	Owners []string
	// Paths are folders the stores can start at or under. {owner.name} and
	// {owner.namespace} are the owner's.
	Paths []string
	// Parameters are the values each parameter can have, exactly, with the
	// same placeholders. One that is left out can only be the connection's
	// default.
	Parameters map[string][]string
}

const (
	phName      = "{owner.name}"
	phNamespace = "{owner.namespace}"
)

var ownerRE = regexp.MustCompile(`^[a-z0-9*]([a-z0-9._*-]{0,62}[a-z0-9*])?$`)

// splitOwner is a rule's owner as namespace and name patterns.
func splitOwner(o string) (ns, name string, err error) {
	s := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(o)), "group:")
	ns, name, ok := strings.Cut(s, "/")
	if !ok {
		ns, name = "default", s
		if strings.Contains(s, "*") {
			return "", "", fmt.Errorf("%q: write the namespace too, such as default/%s, or */* for every group", o, s)
		}
	}
	if !ownerRE.MatchString(ns) || !ownerRE.MatchString(name) {
		return "", "", fmt.Errorf("%q is not a group, such as payments, team-a/payments or team-a/*", o)
	}
	return ns, name, nil
}

// checkTemplate checks a path segment or parameter value with placeholders.
// Two owners must never get the same one from it by accident, so a rule for
// several namespaces names the namespace wherever it names the group, and
// two placeholders are kept apart (see expand).
func checkTemplate(t string) error {
	rest := strings.NewReplacer(phName, "", phNamespace, "").Replace(t)
	switch {
	case strings.ContainsAny(rest, "{}"):
		return errors.New("the placeholders are " + phName + " and " + phNamespace)
	case strings.Contains(rest, "*"):
		return errors.New("no *: a path allows everything under it, and other values are exact")
	case strings.Count(t, phName) > 1 || strings.Count(t, phNamespace) > 1:
		return errors.New("each placeholder once")
	}
	// Names start and end with a letter or digit, so one of these can only
	// be where the two meet or inside one of them, which expand refuses.
	if sep, both := separator(t); both && (sep == "" || strings.Trim(sep, "-_.") != "") {
		return errors.New("only -, _ or . between the placeholders, such as __")
	}
	return nil
}

// separator is what is between the two placeholders of t, when it has both.
func separator(t string) (string, bool) {
	a, b := strings.Index(t, phName), strings.Index(t, phNamespace)
	if a < 0 || b < 0 {
		return "", false
	}
	if a < b {
		return t[a+len(phName) : b], true
	}
	return t[b+len(phNamespace) : a], true
}

// expand fills in the owner. It fails when the owner's name or namespace
// holds what separates them: with {owner.namespace}-{owner.name}, a-b/c and
// a/b-c would be one.
func expand(t, ns, name string) (string, bool) {
	if sep, both := separator(t); both && (strings.Contains(ns, sep) || strings.Contains(name, sep)) {
		return "", false
	}
	return strings.NewReplacer(phName, name, phNamespace, ns).Replace(t), true
}

// check checks the rule as the connection's config has it. params are the
// connection's.
func (r Rule) check(params []Parameter) error {
	if len(r.Owners) == 0 {
		return errors.New("owners is required")
	}
	if len(r.Paths) == 0 {
		return errors.New("paths is required")
	}
	namespaces := map[string]bool{}
	for _, o := range r.Owners {
		ns, _, err := splitOwner(o)
		if err != nil {
			return fmt.Errorf("owners: %w", err)
		}
		namespaces[ns] = true
		if strings.Contains(ns, "*") {
			namespaces["*"], namespaces[""] = true, true // several
		}
	}
	apart := func(t string) error {
		if len(namespaces) > 1 && strings.Contains(t, phName) && !strings.Contains(t, phNamespace) {
			return fmt.Errorf("owners are in several namespaces, so %s needs %s too: two groups with one name would share it", phName, phNamespace)
		}
		return nil
	}
	for _, p := range r.Paths {
		if p == WholeBackend {
			continue
		}
		if msg := speccatalog.CheckSecretPath(p); msg != "" {
			return fmt.Errorf("paths: %q: %s", p, msg)
		}
		for _, seg := range strings.Split(p, "/") {
			if err := checkTemplate(seg); err != nil {
				return fmt.Errorf("paths: %q: %w", p, err)
			}
		}
		if err := apart(p); err != nil {
			return fmt.Errorf("paths: %q: %w", p, err)
		}
	}
	for name, values := range r.Parameters {
		i := slices.IndexFunc(params, func(p Parameter) bool { return p.Name == name })
		if i < 0 {
			return fmt.Errorf("%s is not a parameter of the connection", name)
		}
		if len(values) == 0 {
			return fmt.Errorf("%s: name at least one, or leave it out for the default alone", name)
		}
		for _, v := range values {
			if err := errors.Join(checkTemplate(v), apart(v)); err != nil {
				return fmt.Errorf("%s: %q: %w", name, v, err)
			}
			if sample, _ := expand(v, "a", "a"); !whole(params[i].Pattern, sample) {
				return fmt.Errorf("%s: %q isn't valid, so no store could have it", name, v)
			}
		}
	}
	return nil
}

func (r Rule) forOwner(ns, name string) bool {
	return slices.ContainsFunc(r.Owners, func(o string) bool {
		ons, oname, err := splitOwner(o)
		return err == nil && glob.Match(ons, ns) && glob.Match(oname, name)
	})
}

// allowsPath reports whether path is one of the rule's folders or under
// one: whole folders, so teams/pay does not allow teams/pay-roll.
func (r Rule) allowsPath(path, ns, name string) bool {
	return slices.ContainsFunc(r.Paths, func(t string) bool {
		if t == WholeBackend {
			return true
		}
		segs := strings.Split(t, "/")
		for i, s := range segs {
			v, ok := expand(s, ns, name)
			if !ok {
				return false
			}
			segs[i] = v
		}
		p := strings.Join(segs, "/")
		return path == p || strings.HasPrefix(path, p+"/")
	})
}

func (r Rule) allowsParameter(name, value, def, ons, oname string) bool {
	values, ok := r.Parameters[name]
	if !ok {
		return value == def
	}
	return slices.ContainsFunc(values, func(t string) bool {
		v, ok := expand(t, ons, oname)
		return ok && v == value
	})
}

// Check checks the connection as configured, for its plugin's config.
func (c Connection) Check() error {
	for name, v := range c.Defaults {
		i := slices.IndexFunc(c.Parameters, func(p Parameter) bool { return p.Name == name })
		if i < 0 {
			return fmt.Errorf("defaults: %s is not a parameter of the connection", name)
		}
		if v == "" || !whole(c.Parameters[i].Pattern, v) {
			return fmt.Errorf("defaults: %s: %q isn't valid", name, v)
		}
	}
	for i, r := range c.Allow {
		if err := r.check(c.Parameters); err != nil {
			return fmt.Errorf("allow[%d]: %w", i, err)
		}
	}
	// What a rule of several namespaces cannot do, two rules cannot either.
	places := map[string]string{} // a place with the group's name alone, to the namespace it is for
	for i, r := range c.Allow {
		for _, p := range r.Paths {
			at := strings.Index(p, phName)
			if at < 0 || strings.Contains(p, phNamespace) {
				continue
			}
			for _, o := range r.Owners {
				ns, _, _ := splitOwner(o)
				place := p[:at]
				if other, ok := places[place]; ok && other != ns {
					return fmt.Errorf("allow[%d]: paths: %q: another rule gives it to groups of the namespace %s: two groups with one name would share it, so add %s", i, p, other, phNamespace)
				}
				places[place] = ns
			}
		}
	}
	return nil
}

func whole(re *regexp.Regexp, v string) bool { return re == nil || re.FindString(v) == v && v != "" }

// storeSpec is what of a SecretStore's spec decides where it is.
type storeSpec struct {
	Owner      string            `json:"owner"`
	Connection string            `json:"connection"`
	Path       string            `json:"path"`
	Parameters map[string]string `json:"parameters"`
}

// resolve holds a store to the connection's limits: the store, or what is
// wrong with it. Nothing of it falls back to something else.
func (c Connection) resolve(ref string, sp storeSpec) (Store, *NotReadyError) {
	bad := func(reason, field, format string, a ...any) (Store, *NotReadyError) {
		return Store{}, &NotReadyError{Reason: reason, Field: field, Message: fmt.Sprintf(format, a...)}
	}
	owner, err := speccatalog.ParseRef(sp.Owner, "group")
	if err != nil || !strings.HasPrefix(owner, "group:") {
		return bad(OutsideLimits, "spec.owner", "The store needs a group as its owner.")
	}
	if sp.Path != "" {
		if msg := speccatalog.CheckSecretPath(sp.Path); msg != "" {
			return bad(BadPath, "spec.path", "The path isn't valid: %s.", msg)
		}
	}
	st := Store{Ref: ref, Owner: owner, Path: sp.Path, Parameters: map[string]string{}}
	for name := range sp.Parameters {
		if !slices.ContainsFunc(c.Parameters, func(p Parameter) bool { return p.Name == name }) {
			return bad(BadParameter, "spec.parameters."+name, "The connection %s has no parameter %s.", c.Name, name)
		}
	}
	for _, p := range c.Parameters {
		v, set := sp.Parameters[p.Name]
		if !set {
			v = c.Defaults[p.Name]
		}
		switch {
		case v == "" && p.Required:
			return bad(BadParameter, "spec.parameters."+p.Name, "The store needs the parameter %s: the connection %s has no default for it.", p.Name, c.Name)
		case v == "":
			continue
		case !whole(p.Pattern, v):
			return bad(BadParameter, "spec.parameters."+p.Name, "The parameter %s isn't valid.", p.Name)
		}
		st.Parameters[p.Name] = v
	}
	ns, name, _ := strings.Cut(strings.TrimPrefix(owner, "group:"), "/")
	var rules []Rule
	for _, r := range c.Allow {
		if r.forOwner(ns, name) {
			rules = append(rules, r)
		}
	}
	if len(rules) == 0 {
		return bad(OutsideLimits, "spec.connection", "%s can't use the connection %s. Ask an administrator to allow it.", owner, c.Name)
	}
	// Narrowed step by step, so the message names the first thing that no
	// rule allows with what comes before it.
	at := sp.Path
	if at == "" {
		at = "the whole backend"
	}
	if rules = slices.DeleteFunc(rules, func(r Rule) bool { return !r.allowsPath(sp.Path, ns, name) }); len(rules) == 0 {
		return bad(OutsideLimits, "spec.path", "%s can't use %s on the connection %s. Ask an administrator to allow it.", owner, at, c.Name)
	}
	for _, p := range c.Parameters {
		v := st.Parameters[p.Name]
		if rules = slices.DeleteFunc(rules, func(r Rule) bool { return !r.allowsParameter(p.Name, v, c.Defaults[p.Name], ns, name) }); len(rules) == 0 {
			if v == "" {
				v = "none"
			}
			return bad(OutsideLimits, "spec.parameters."+p.Name, "%s can't use the %s %s here on the connection %s. Ask an administrator to allow it.", owner, p.Name, v, c.Name)
		}
	}
	return st, nil
}
