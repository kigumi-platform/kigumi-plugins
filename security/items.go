package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// The problems of each entity, as the pages show them. The replica that
// works keeps them with how the entity stands, so that nobody has to work
// them out again to read them.

// item is a problem of one entity. Its names are short, as there are
// millions of them.
type item struct {
	Key      string             `json:"k"`
	ID       string             `json:"i"`
	Aliases  []string           `json:"a,omitempty"`
	Kind     findings.Kind      `json:"n"`
	Severity findings.Severity  `json:"s"`
	Title    string             `json:"t,omitempty"` // not for a vulnerability
	URL      string             `json:"r,omitempty"` // the same
	Package  *findings.Package  `json:"p,omitempty"`
	Location *findings.Location `json:"l,omitempty"`
	Level    level              `json:"e,omitempty"`
	Due      day                `json:"d,omitempty"`
	First    day                `json:"f"`
	Marks    marked             `json:"m,omitempty"`
	Where    where              `json:"w,omitempty"`
	Tools    []says             `json:"b"`
	By       string             `json:"y,omitempty"` // as in stands
	Decision *findings.Decision `json:"c,omitempty"` // when By is inTool
}

// says is how bad a tool says it is.
type says struct {
	Tool     string            `json:"t"`
	Severity findings.Severity `json:"s"`
}

func (p *stands) item() *item {
	i := &item{Key: p.Key, ID: p.ID, Aliases: p.Aliases, Kind: p.Kind, Severity: p.Severity, Title: p.Title, URL: p.URL, Package: p.Package, Location: p.Location,
		Level: p.level, Due: p.due, First: p.first, Marks: p.marks, Where: p.where, By: p.by}
	for _, b := range p.problem.By {
		if s := (says{b.Tool, b.Severity}); !slices.Contains(i.Tools, s) {
			i.Tools = append(i.Tools, s)
		}
	}
	if p.by == inTool {
		i.Decision = p.Decision
	}
	return i
}

// urgency orders items: open ones first, then by level, due day and
// severity.
func urgency(a, b *item) int {
	due := func(i *item) day { return cmp.Or(i.Due, 1<<30) }
	if (a.By == "") != (b.By == "") {
		return cmp.Compare(len(a.By), len(b.By))
	}
	return cmp.Or(cmp.Compare(b.Level, a.Level), cmp.Compare(due(a), due(b)),
		slices.Index(findings.Severities, a.Severity)-slices.Index(findings.Severities, b.Severity), strings.Compare(a.ID, b.ID), strings.Compare(a.Key, b.Key))
}

// keepItems puts the problems of all in k when they aren't those of was.
func (k *kept) keepItems(was *kept, all judged) error {
	items := make([]*item, 0, len(all))
	for _, p := range all {
		items = append(items, p.item())
	}
	slices.SortFunc(items, urgency)
	tools, urgent := map[string]bool{}, 0
	for n, i := range items {
		for _, t := range i.Tools {
			tools[t.Tool] = true
		}
		if i.urgent() {
			urgent = n + 1 // they are all before the others
		}
	}
	k.standing.Tools = sortedKeys(tools)
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	k.standing.Hash = hex.EncodeToString(sum[:12])
	if was != nil && was.standing != nil && was.standing.Hash == k.standing.Hash {
		return nil
	}
	if k.items, err = pack(items[:urgent]); err != nil {
		return err
	}
	k.rest, err = pack(items[urgent:])
	return err
}

// urgent says that i is to be fixed, and can't wait.
func (i *item) urgent() bool { return i.By == "" && i.Level > later }

const entitiesARead = 200

// items gives each the problems of each of the entities that has any.
func (s *server) items(ctx context.Context, refs []string, each func(ref string, items []*item)) error {
	return s.readItems(ctx, "rest", refs, each)
}

// urgentItems are only those that can't wait: a few of the many, so it takes
// a fraction of the time.
func (s *server) urgentItems(ctx context.Context, refs []string, each func(ref string, items []*item)) error {
	return s.readItems(ctx, "NULL", refs, each)
}

func (s *server) readItems(ctx context.Context, rest string, refs []string, each func(ref string, items []*item)) error {
	for part := range slices.Chunk(refs, entitiesARead) {
		args := make([]any, len(part))
		for i, ref := range part {
			args[i] = ref
		}
		err := s.db.Each(ctx, `SELECT entity, body, `+rest+` FROM problems WHERE entity IN `+marksFor(1, len(part)), args, func(scan func(...any) error) error {
			var ref string
			var body, rest []byte
			if err := scan(&ref, &body, &rest); err != nil {
				return err
			}
			var items []*item
			if err := unpack(body, &items); err != nil {
				return err
			}
			if rest != nil {
				var more []*item
				if err := unpack(rest, &more); err != nil {
					return err
				}
				items = append(items, more...)
			}
			each(ref, items)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// abouts are what is told of vulnerabilities, by their ids.
func (s *server) abouts(ctx context.Context, ids []string) (map[string]about, error) {
	out := map[string]about{}
	for part := range slices.Chunk(ids, entitiesARead) {
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		err := s.db.Each(ctx, `SELECT id, title, description, url, scores FROM vulnerabilities WHERE id IN `+marksFor(1, len(part)), args, func(scan func(...any) error) error {
			var a about
			var scores string
			if err := scan(&a.id, &a.title, &a.description, &a.url, &scores); err != nil {
				return err
			}
			err := json.Unmarshal([]byte(scores), &a.scores)
			out[a.id] = a
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
