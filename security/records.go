package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// What the database has. A replica holds the entities and subjects in
// memory, and reads problems and clocks only when it needs them, so its
// memory goes by how many images there are and not by their problems.

// historyDays is for how long how entities stood is kept.
const historyDays = 400

// kept is what is kept of an entity. A Repository is one when it has
// problems in files that are no service's.
type kept struct {
	entity, parent, environment string
	owners                      []string
	folders                     []running.Folder
	how                         string
	uses                        []running.Use
	message                     string
	since                       map[string]since // by place; its own is ""
	standing                    *standing        // nil before it was worked out
	items                       []byte           // its problems, only to save them; nil when they are the same
	rest                        []byte           // those after them that can wait or need no fix
	looked, next                time.Time
	tries                       int
	gone                        bool
}

// subject is what can have problems: an image by its digest, or an entity.
type subject struct {
	name    string
	num     int64
	answers map[string]*known // by source
	asked   string            // the sources that were asked: ,a,b,
	related *relation         // nil while it isn't known
	next    time.Time
	tries   int
	used    time.Time
	gone    bool
}

// known is what a source last told of a subject.
type known struct {
	Scans     []findings.Scan `json:"scans,omitempty"`
	Of        string          `json:"of,omitempty"` // the image that was scanned, when it is a related one
	Count     int             `json:"count,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	Hash      string          `json:"hash,omitempty"` // of its findings
	// Why there are no scans, or, with some, why there are no newer ones.
	Reason  findings.Reason `json:"reason,omitempty"`
	Message string          `json:"message,omitempty"`
}

// about is what is told of a vulnerability, once for all that have it.
type about struct {
	id, title, description, url string
	scores                      []findings.Score
}

// blob is what a source found in a subject, as the database keeps it.
type blob struct {
	num    int64
	source string
	hash   string
	body   []byte   // nil to drop it
	ids    []string // the names of its problems
}

// change is what a step keeps, all or nothing.
type change struct {
	entities []*kept
	subjects []*subject
	blobs    []blob
	about    map[string]about
	clocks   map[string][]byte // by place, nil to drop it
	days     []stood
	accepted map[string]*acceptance // by ref, nil to drop it
}

func (c *change) empty() bool {
	return len(c.entities)+len(c.subjects)+len(c.blobs)+len(c.about)+len(c.clocks)+len(c.days)+len(c.accepted) == 0
}

// stood is how an entity stood on a day.
type stood struct {
	entity string
	day    day
	counts string
}

func bit(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

var (
	zips   = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}
	unzips = sync.Pool{New: func() any { return new(gzip.Reader) }}
)

// pack writes v as gzipped JSON.
func pack(v any) ([]byte, error) {
	var b bytes.Buffer
	z := zips.Get().(*gzip.Writer)
	defer zips.Put(z)
	z.Reset(&b)
	if err := json.NewEncoder(z).Encode(v); err != nil {
		return nil, err
	}
	err := z.Close()
	return b.Bytes(), err
}

func unpack(b []byte, v any) error {
	z := unzips.Get().(*gzip.Reader)
	defer unzips.Put(z)
	if err := z.Reset(bytes.NewReader(b)); err != nil {
		return err
	}
	return json.NewDecoder(z).Decode(v)
}

// packFindings is what to keep of fs. What is told of a vulnerability goes
// to abouts, since many images have the same.
func packFindings(fs []findings.Finding, abouts map[string]about) (b blob, err error) {
	short, ids := make([]findings.Finding, len(fs)), map[string]bool{}
	for i, f := range fs {
		ids[f.ID] = true
		if f.Kind == findings.Vulnerability {
			if was, ok := abouts[f.ID]; !ok || was.description == "" && f.Description != "" {
				abouts[f.ID] = about{f.ID, f.Title, f.Description, f.URL, f.Scores}
			}
			f.Title, f.Description, f.URL, f.Scores = "", "", "", nil
			for _, a := range f.Aliases {
				ids[a] = true
			}
		}
		short[i] = f
	}
	raw, err := json.Marshal(short)
	if err != nil {
		return b, err
	}
	sum := sha256.Sum256(raw)
	b.hash, b.ids = hex.EncodeToString(sum[:16]), slices.Sorted(maps.Keys(ids))
	b.body, err = pack(json.RawMessage(raw))
	return b, err
}

// marksFor are n groups of placeholders of size marks each.
func marksFor(n, size int) string {
	one := "(" + strings.TrimSuffix(strings.Repeat("?, ", size), ", ") + ")"
	return strings.TrimSuffix(strings.Repeat(one+", ", n), ", ")
}

const rowsAtOnce = 100

// save keeps c. The revision's row is held until all of it is there, so who
// reads a revision has everything before it. New subjects get their number.
func (s *server) save(ctx context.Context, c *change) error {
	if c.empty() {
		return nil
	}
	return s.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE revision SET rev = rev + 1 WHERE id = 1`); err != nil {
			return err
		}
		var rev int64
		if err := tx.Row(`SELECT rev FROM revision WHERE id = 1`, nil, &rev); err != nil {
			return err
		}
		for _, k := range c.entities {
			uses, _ := json.Marshal(k.uses)
			since, _ := json.Marshal(k.since)
			owners, _ := json.Marshal(k.owners)
			folders, _ := json.Marshal(k.folders)
			var stands []byte
			if k.standing != nil {
				stands, _ = json.Marshal(k.standing)
			}
			if _, err := tx.Exec(`INSERT INTO entities (entity, parent, environment, owners, folders, how, uses, message, since, standing, looked_at, next_at, tries, gone, rev) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (entity) DO UPDATE SET parent = excluded.parent, environment = excluded.environment, owners = excluded.owners, folders = excluded.folders, how = excluded.how, uses = excluded.uses, message = excluded.message, since = excluded.since,
				standing = excluded.standing, looked_at = excluded.looked_at, next_at = excluded.next_at, tries = excluded.tries, gone = excluded.gone, rev = excluded.rev`,
				k.entity, k.parent, k.environment, string(owners), string(folders), k.how, string(uses), k.message, string(since), string(stands), store.Nanos(k.looked), store.Nanos(k.next), k.tries, bit(k.gone), rev); err != nil {
				return err
			}
			var err error
			if k.gone {
				_, err = tx.Exec(`DELETE FROM problems WHERE entity = ?`, k.entity)
			} else if k.items != nil {
				_, err = tx.Exec(`INSERT INTO problems (entity, body, rest) VALUES (?, ?, ?) ON CONFLICT (entity) DO UPDATE SET body = excluded.body, rest = excluded.rest`, k.entity, k.items, k.rest)
			}
			if err != nil {
				return err
			}
		}
		for _, k := range c.subjects {
			answers, _ := json.Marshal(k.answers)
			var related []byte
			if k.related != nil {
				related, _ = json.Marshal(k.related)
			}
			if _, err := tx.Exec(`INSERT INTO subjects (subject, num, answers, asked, related, next_at, tries, used_at, gone, rev) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (subject) DO UPDATE SET answers = excluded.answers, asked = excluded.asked, related = excluded.related, next_at = excluded.next_at, tries = excluded.tries,
				used_at = excluded.used_at, gone = excluded.gone, rev = excluded.rev`,
				k.name, k.num, string(answers), k.asked, string(related), store.Nanos(k.next), k.tries, store.Nanos(k.used), bit(k.gone), rev); err != nil {
				return err
			}
			if k.gone {
				for _, q := range []string{`DELETE FROM findings WHERE num = ?`, `DELETE FROM found WHERE num = ?`} {
					if _, err := tx.Exec(q, k.num); err != nil {
						return err
					}
				}
			}
		}
		for _, b := range c.blobs {
			if _, err := tx.Exec(`DELETE FROM found WHERE num = ? AND source = ?`, b.num, b.source); err != nil {
				return err
			}
			if b.body == nil {
				if _, err := tx.Exec(`DELETE FROM findings WHERE num = ? AND source = ?`, b.num, b.source); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec(`INSERT INTO findings (num, source, hash, body) VALUES (?, ?, ?, ?) ON CONFLICT (num, source) DO UPDATE SET hash = excluded.hash, body = excluded.body`, b.num, b.source, b.hash, b.body); err != nil {
				return err
			}
			for part := range slices.Chunk(b.ids, rowsAtOnce) {
				args := make([]any, 0, 3*len(part))
				for _, id := range part {
					args = append(args, id, b.num, b.source)
				}
				if _, err := tx.Exec(`INSERT INTO found (id, num, source) VALUES `+marksFor(len(part), 3), args...); err != nil {
					return err
				}
			}
		}
		for part := range slices.Chunk(slices.Sorted(maps.Keys(c.about)), rowsAtOnce) {
			args := make([]any, 0, 5*len(part))
			for _, id := range part {
				a := c.about[id]
				scores, _ := json.Marshal(a.scores)
				args = append(args, a.id, store.Text(a.title), store.Text(a.description), a.url, string(scores))
			}
			if _, err := tx.Exec(`INSERT INTO vulnerabilities (id, title, description, url, scores) VALUES `+marksFor(len(part), 5)+`
				ON CONFLICT (id) DO UPDATE SET title = excluded.title, description = excluded.description, url = excluded.url, scores = excluded.scores
				WHERE vulnerabilities.description = '' AND excluded.description <> ''`, args...); err != nil {
				return err
			}
		}
		for place, body := range c.clocks {
			var err error
			if body == nil {
				_, err = tx.Exec(`DELETE FROM clocks WHERE place = ?`, place)
			} else {
				_, err = tx.Exec(`INSERT INTO clocks (place, body) VALUES (?, ?) ON CONFLICT (place) DO UPDATE SET body = excluded.body`, place, body)
			}
			if err != nil {
				return err
			}
		}
		for ref, a := range c.accepted {
			var err error
			if a == nil {
				_, err = tx.Exec(`DELETE FROM acceptances WHERE ref = ?`, ref)
			} else {
				body, _ := json.Marshal(a)
				_, err = tx.Exec(`INSERT INTO acceptances (ref, body) VALUES (?, ?) ON CONFLICT (ref) DO UPDATE SET body = excluded.body`, ref, string(body))
			}
			if err != nil {
				return err
			}
		}
		for _, d := range c.days {
			if _, err := tx.Exec(`INSERT INTO days (entity, day, counts, rev) VALUES (?, ?, ?, ?) ON CONFLICT (entity, day) DO UPDATE SET counts = excluded.counts, rev = excluded.rev`, d.entity, d.day.String(), d.counts, rev); err != nil {
				return err
			}
		}
		return nil
	})
}

// purge drops what has been gone for long enough that every replica that
// runs has seen it, and what nothing needs any more.
func (s *server) purge(ctx context.Context, before time.Time) error {
	at := store.Nanos(before)
	if _, err := s.db.Exec(ctx, `DELETE FROM entities WHERE gone = 1 AND next_at < ?`, at); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM subjects WHERE gone = 1 AND next_at < ?`, at); err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM days WHERE NOT EXISTS (SELECT 1 FROM entities e WHERE e.entity = days.entity)`,
		`DELETE FROM vulnerabilities WHERE NOT EXISTS (SELECT 1 FROM found f WHERE f.id = vulnerabilities.id)`,
	} {
		if _, err := s.db.Exec(ctx, q); err != nil {
			return err
		}
	}
	// The last one before what is kept says how it started.
	_, err := s.db.Exec(ctx, `DELETE FROM days WHERE EXISTS (SELECT 1 FROM days l WHERE l.entity = days.entity AND l.day > days.day AND l.day <= ?)`,
		(dayOf(s.now()) - historyDays).String())
	return err
}

// records is what the database has, as a replica last read it. Its values
// are never changed, only replaced.
type records struct {
	rev      int64
	entities map[string]*kept
	subjects map[string]*subject
	days     map[string]packed // how each entity stood on the days of the chart
}

// snapshot is what the database has now, for the caller to keep.
func (s *server) snapshot(ctx context.Context) (records, error) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if err := s.follow(ctx); err != nil {
		return records{}, err
	}
	return records{s.records.rev, maps.Clone(s.records.entities), maps.Clone(s.records.subjects), maps.Clone(s.records.days)}, nil
}

// follow reads what is new into s.records. s.recMu is held.
func (s *server) follow(ctx context.Context) error {
	var rev int64
	if err := s.db.Row(ctx, `SELECT rev FROM revision WHERE id = 1`, nil, &rev); err != nil {
		return err
	}
	have := s.records
	if have.entities != nil && rev == have.rev {
		return nil
	}
	after := have.rev
	if have.entities == nil || rev < have.rev { // the first time, or another database
		have, after = records{entities: map[string]*kept{}, subjects: map[string]*subject{}, days: map[string]packed{}}, -1
	}
	var es []*kept
	err := s.db.Each(ctx, `SELECT entity, parent, environment, owners, folders, how, uses, message, since, standing, looked_at, next_at, tries, gone FROM entities WHERE rev > ? AND rev <= ?`, []any{after, rev}, func(scan func(...any) error) error {
		k := &kept{}
		var owners, folders, uses, since, stands string
		var looked, next, gone int64
		if err := scan(&k.entity, &k.parent, &k.environment, &owners, &folders, &k.how, &uses, &k.message, &since, &stands, &looked, &next, &k.tries, &gone); err != nil {
			return err
		}
		k.looked, k.next, k.gone = store.Time(looked), store.Time(next), gone == 1
		es = append(es, k)
		if stands != "" {
			if err := json.Unmarshal([]byte(stands), &k.standing); err != nil {
				return err
			}
		}
		if err := json.Unmarshal([]byte(since), &k.since); err != nil {
			return err
		}
		if err := errors.Join(json.Unmarshal([]byte(owners), &k.owners), json.Unmarshal([]byte(folders), &k.folders)); err != nil {
			return err
		}
		return json.Unmarshal([]byte(uses), &k.uses)
	})
	if err != nil {
		return err
	}
	var ss []*subject
	err = s.db.Each(ctx, `SELECT subject, num, answers, asked, related, next_at, tries, used_at, gone FROM subjects WHERE rev > ? AND rev <= ?`, []any{after, rev}, func(scan func(...any) error) error {
		k := &subject{}
		var answers, related string
		var next, used, gone int64
		if err := scan(&k.name, &k.num, &answers, &k.asked, &related, &next, &k.tries, &used, &gone); err != nil {
			return err
		}
		k.next, k.used, k.gone = store.Time(next), store.Time(used), gone == 1
		ss = append(ss, k)
		if related != "" {
			if err := json.Unmarshal([]byte(related), &k.related); err != nil {
				return err
			}
		}
		return json.Unmarshal([]byte(answers), &k.answers)
	})
	if err != nil {
		return err
	}
	if err := s.followDays(ctx, have.days, after, rev); err != nil {
		return err
	}
	for _, k := range es {
		if k.gone {
			delete(have.entities, k.entity)
			delete(have.days, k.entity)
		} else {
			have.entities[k.entity] = k
		}
	}
	for _, k := range ss {
		if k.gone {
			delete(have.subjects, k.name)
		} else {
			have.subjects[k.name] = k
		}
	}
	have.rev = rev
	s.records = have
	return nil
}

// acceptances are the RiskAcceptances that are applied, by ref.
func (s *server) acceptances(ctx context.Context) (map[string]*acceptance, error) {
	out := map[string]*acceptance{}
	err := s.db.Each(ctx, `SELECT body FROM acceptances`, nil, func(scan func(...any) error) error {
		var body string
		if err := scan(&body); err != nil {
			return err
		}
		a := &acceptance{}
		if err := json.Unmarshal([]byte(body), a); err != nil {
			return err
		}
		out[a.Ref] = a
		return nil
	})
	return out, err
}

// asMap is what the catalog had when the replica that works last looked.
func (r *records) asMap() *running.Map {
	m := &running.Map{Targets: map[string]*running.Target{}, Repositories: map[string]*running.Repository{}, Complete: true}
	for name := range r.subjects {
		if strings.HasPrefix(name, "repository:") {
			m.Repositories[name] = &running.Repository{Ref: name}
		}
	}
	for ref, k := range r.entities {
		kind, _, _ := strings.Cut(ref, ":")
		if kind == "repository" {
			m.Repositories[ref] = &running.Repository{Ref: ref, Owners: k.owners}
			continue
		}
		m.Targets[ref] = &running.Target{Ref: ref, Kind: kind, Parent: k.parent, Environment: k.environment, Folders: k.folders, Owners: k.owners}
	}
	return m
}

// problems are those of k, each once.
func (s *server) problems(ctx context.Context, k *subject) ([]*problem, error) {
	if k == nil {
		return nil, nil
	}
	var rs []result
	err := s.db.Each(ctx, `SELECT source, body FROM findings WHERE num = ?`, []any{k.num}, func(scan func(...any) error) error {
		var r result
		var body []byte
		if err := scan(&r.source, &body); err != nil {
			return err
		}
		a := k.answers[r.source]
		if a == nil {
			return nil
		}
		r.scans = a.Scans
		if err := unpack(body, &r.findings); err != nil {
			return err
		}
		rs = append(rs, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rs, func(a, b result) int { return cmp.Compare(a.source, b.source) })
	return join(rs), nil
}

// clocks are those of a place.
func (s *server) clocks(ctx context.Context, place string) (map[string]*clock, []byte, error) {
	out := map[string]*clock{}
	var body []byte
	err := s.db.Each(ctx, `SELECT body FROM clocks WHERE place = ?`, []any{place}, func(scan func(...any) error) error { return scan(&body) })
	if err == nil && body != nil {
		err = unpack(body, &out)
	}
	return out, body, err
}
