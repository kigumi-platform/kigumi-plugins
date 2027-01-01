package main

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"unique"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// The problems that can't wait, in memory: what the page lists of them, and
// what teams are told. Reading them from the database takes seconds in a
// company with many thousands of services, and few change at a time.

// brief is an item with only what a list of problems needs. Many entities
// have the same problem, package and tools, which are in memory once.
type brief struct {
	what     uint64 // the hash of its key
	of       unique.Handle[named]
	pkg      unique.Handle[string] // its package's name, "" without one
	tools    unique.Handle[string] // their names, a line each
	due      day
	level    level
	severity findings.Severity
	fixable  bool
}

// named is what a problem is, wherever it is.
type named struct {
	id, title string
	kind      findings.Kind
	aliases   string // a line each
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func (i *item) brief() brief {
	var tools []string
	for _, t := range i.Tools {
		if !slices.Contains(tools, t.Tool) {
			tools = append(tools, t.Tool)
		}
	}
	b := brief{of: unique.Make(named{i.ID, i.Title, i.Kind, strings.Join(i.Aliases, "\n")}), tools: unique.Make(strings.Join(tools, "\n")),
		due: i.Due, level: i.Level, severity: i.Severity, fixable: i.fixable()}
	name := ""
	if i.Package != nil {
		name = i.Package.Name
	}
	b.pkg = unique.Make(name)
	return b
}

// ids are all its names, the best one first.
func (n named) ids() []string { return append([]string{n.id}, lines(n.aliases)...) }

// before orders briefs of open problems as urgency does items.
func (b *brief) before(o *brief) bool {
	due := func(b *brief) day { return cmp.Or(b.due, 1<<30) }
	return cmp.Or(cmp.Compare(o.level, b.level), cmp.Compare(due(b), due(o)),
		slices.Index(findings.Severities, b.severity)-slices.Index(findings.Severities, o.severity)) < 0
}

// urgents are those of every entity that has any.
type urgents struct {
	mu sync.Mutex
	of map[string]urgentOf
}

// urgentOf are an entity's, as of a standing with this hash. Nobody changes
// them.
type urgentOf struct {
	hash string
	is   []brief
}

// urgentOnes answers the problems that can't wait of the units that have
// any, and reads only those that changed since somebody asked last.
func (s *server) urgentOnes(ctx context.Context, have records, units []*unit) (map[string][]brief, error) {
	x := &s.urgents
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.of == nil {
		x.of = map[string]urgentOf{}
	}
	for ref := range x.of {
		if k := have.entities[ref]; k == nil || !k.standing.hasUrgent() {
			delete(x.of, ref)
		}
	}
	hash, read := map[string]string{}, []string{}
	for _, u := range units {
		if u.standing.hasUrgent() && x.of[u.Ref].hash != u.standing.Hash {
			hash[u.Ref] = u.standing.Hash
			read = append(read, u.Ref)
		}
	}
	err := s.urgentItems(ctx, read, func(ref string, items []*item) {
		is := make([]brief, len(items))
		for n, i := range items {
			is[n] = i.brief()
			is[n].what = hashOf(i.Key)
		}
		x.of[ref] = urgentOf{hash[ref], is}
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string][]brief, len(units))
	for _, u := range units {
		if u.standing.hasUrgent() {
			out[u.Ref] = x.of[u.Ref].is
		}
	}
	return out, nil
}

// hasUrgent says whether any of its problems can't wait.
func (s *standing) hasUrgent() bool { return s != nil && s.FixNow+s.FixSoon+s.Plan > 0 }
