package main

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// How an entity's images are known.
const (
	howDeployed = "deployed" // a deploy tool says that they run
	howNewest   = "newest"   // only the newest in its registry
)

// use is an image an entity runs.
type use struct {
	Image  string `json:"image"` // with its tag
	Digest string `json:"digest,omitempty"`
	// ByTag says that the digest is the one the tag had when the
	// deployment was first seen.
	ByTag      bool   `json:"byTag,omitempty"`
	Deployment string `json:"deployment,omitempty"` // plugin and id
}

// kept is what is kept of an entity.
type kept struct {
	entity, parent, environment string
	how                         string
	uses                        []use
	message                     string
	looked, next                time.Time
	tries                       int
	gone                        bool
}

// keptImage is what is kept of an image.
type keptImage struct {
	image           string
	known           bool
	hits            []hit
	parts           int
	method, tool    string
	observed        time.Time
	reason, message string
	fingerprint     string
	first, next     time.Time
	tries           int
	used            time.Time
	gone            bool
}

// change is what one step of the engine keeps, all or nothing.
type change struct {
	entities []*kept
	images   []*keptImage
}

func bit(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// save keeps c. The revision's row is held until all of it is there, so who
// reads a revision has everything before it.
func (s *server) save(ctx context.Context, c change) error {
	if len(c.entities)+len(c.images) == 0 {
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
			if _, err := tx.Exec(`INSERT INTO entities (entity, parent, environment, how, uses, message, looked_at, next_at, tries, gone, rev) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (entity) DO UPDATE SET parent = excluded.parent, environment = excluded.environment, how = excluded.how, uses = excluded.uses, message = excluded.message,
				looked_at = excluded.looked_at, next_at = excluded.next_at, tries = excluded.tries, gone = excluded.gone, rev = excluded.rev`,
				k.entity, k.parent, k.environment, k.how, string(uses), k.message, store.Nanos(k.looked), store.Nanos(k.next), k.tries, bit(k.gone), rev); err != nil {
				return err
			}
		}
		for _, k := range c.images {
			hits, _ := json.Marshal(k.hits)
			if _, err := tx.Exec(`INSERT INTO images (image, known, software, parts, method, tool, observed_at, reason, message, fingerprint, first_at, next_at, tries, used_at, gone, rev) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (image) DO UPDATE SET known = excluded.known, software = excluded.software, parts = excluded.parts, method = excluded.method, tool = excluded.tool,
				observed_at = excluded.observed_at, reason = excluded.reason, message = excluded.message, fingerprint = excluded.fingerprint, first_at = excluded.first_at,
				next_at = excluded.next_at, tries = excluded.tries, used_at = excluded.used_at, gone = excluded.gone, rev = excluded.rev`,
				k.image, bit(k.known), string(hits), k.parts, k.method, k.tool, store.Nanos(k.observed), k.reason, k.message, k.fingerprint, store.Nanos(k.first),
				store.Nanos(k.next), k.tries, store.Nanos(k.used), bit(k.gone), rev); err != nil {
				return err
			}
		}
		return nil
	})
}

// purge drops what has been gone for long enough that every replica that
// runs has seen it.
func (s *server) purge(ctx context.Context, before time.Time) error {
	for _, q := range []string{`DELETE FROM entities WHERE gone = 1 AND next_at < ?`, `DELETE FROM images WHERE gone = 1 AND next_at < ?`} {
		if _, err := s.db.Exec(ctx, q, store.Nanos(before)); err != nil {
			return err
		}
	}
	return nil
}

// records is what the database has, as a replica last read it. Its values
// are never changed, only replaced.
type records struct {
	rev      int64
	entities map[string]*kept
	images   map[string]*keptImage
}

// snapshot is what the database has now, for the caller to keep.
func (s *server) snapshot(ctx context.Context) (records, error) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if err := s.follow(ctx); err != nil {
		return records{}, err
	}
	return records{s.records.rev, maps.Clone(s.records.entities), maps.Clone(s.records.images)}, nil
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
	since := have.rev
	if have.entities == nil || rev < have.rev { // the first time, or another database
		have, since = records{entities: map[string]*kept{}, images: map[string]*keptImage{}}, -1
	}
	var es []*kept
	err := s.db.Each(ctx, `SELECT entity, parent, environment, how, uses, message, looked_at, next_at, tries, gone FROM entities WHERE rev > ? AND rev <= ?`, []any{since, rev}, func(scan func(...any) error) error {
		k, uses := &kept{}, ""
		var looked, next, gone int64
		if err := scan(&k.entity, &k.parent, &k.environment, &k.how, &uses, &k.message, &looked, &next, &k.tries, &gone); err != nil {
			return err
		}
		k.looked, k.next, k.gone = store.Time(looked), store.Time(next), gone == 1
		es = append(es, k)
		return json.Unmarshal([]byte(uses), &k.uses)
	})
	if err != nil {
		return err
	}
	var is []*keptImage
	err = s.db.Each(ctx, `SELECT image, known, software, parts, method, tool, observed_at, reason, message, fingerprint, first_at, next_at, tries, used_at, gone FROM images WHERE rev > ? AND rev <= ?`, []any{since, rev}, func(scan func(...any) error) error {
		k, hits := &keptImage{}, ""
		var known, observed, first, next, used, gone int64
		if err := scan(&k.image, &known, &hits, &k.parts, &k.method, &k.tool, &observed, &k.reason, &k.message, &k.fingerprint, &first, &next, &k.tries, &used, &gone); err != nil {
			return err
		}
		k.known, k.gone = known == 1, gone == 1
		k.observed, k.first, k.next, k.used = store.Time(observed), store.Time(first), store.Time(next), store.Time(used)
		is = append(is, k)
		return json.Unmarshal([]byte(hits), &k.hits)
	})
	if err != nil {
		return err
	}
	for _, k := range es {
		if k.gone {
			delete(have.entities, k.entity)
		} else {
			have.entities[k.entity] = k
		}
	}
	for _, k := range is {
		if k.gone {
			delete(have.images, k.image)
		} else {
			have.images[k.image] = k
		}
	}
	have.rev = rev
	s.records = have
	return nil
}
