package main

import (
	"context"
	"embed"
	"encoding/json"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.MustLoad(migrationFiles, "migrations")

// keepFor is how long changes and daily totals are kept: a year, and some
// to compare the same month with.
const keepFor = 400 * 24 * time.Hour

// records are the results and what they were worked out from.
type records struct{ db *store.DB }

// place is where an entity stands on a scorecard.
type place struct {
	state state
	level string // the level's id; "" below the first
	score int    // -1 while nothing is known
}

// row is an entity's kept result.
type row struct {
	entity string
	place
	checks     string // JSON of []keptCheck
	rule, hash string
	goals      string // the ids, with a space between
	since      time.Time
}

// kept are w's checks.
func (w *row) kept() []keptCheck {
	var out []keptCheck
	json.Unmarshal([]byte(w.checks), &out)
	return out
}

// keptCheck is a check's result as it is kept.
type keptCheck struct {
	ID     string `json:"id"`
	Status status `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// change is a result that is new or not what it was.
type change struct {
	row
	was    *row // nil when the entity had none
	reason string
	owner  string // of the entity, "" for none
	tell   bool   // the owner of a drop
}

// marks are n parameters for an IN list.
func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func args[T any](first []any, rest []T) []any {
	for _, v := range rest {
		first = append(first, v)
	}
	return first
}

// rows are the results on card of the entities refs name.
func (r *records) rows(ctx context.Context, card string, refs []string) (map[string]*row, error) {
	out := map[string]*row{}
	if len(refs) == 0 {
		return out, nil
	}
	err := r.db.Each(ctx, `SELECT entity, state, level_id, score, checks, rule, entity_hash, goals, since FROM results WHERE scorecard = ? AND entity IN (`+marks(len(refs))+`)`,
		args([]any{card}, refs), func(scan func(...any) error) error {
			w, since := &row{}, int64(0)
			err := scan(&w.entity, &w.state, &w.level, &w.score, &w.checks, &w.rule, &w.hash, &w.goals, &since)
			w.since = store.Time(since)
			out[w.entity] = w
			return err
		})
	return out, err
}

// save keeps results, as a change each that moved, and as a notice each
// whose owner is to be told.
func (r *records) save(ctx context.Context, card string, cs []change, now time.Time) error {
	if len(cs) == 0 {
		return nil
	}
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		for _, c := range cs {
			if _, err := tx.Exec(`INSERT INTO results (scorecard, entity, state, level_id, score, checks, rule, entity_hash, goals, since) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (scorecard, entity) DO UPDATE SET state = excluded.state, level_id = excluded.level_id, score = excluded.score,
				checks = excluded.checks, rule = excluded.rule, entity_hash = excluded.entity_hash, goals = excluded.goals, since = excluded.since`,
				card, c.entity, string(c.state), c.level, c.score, c.checks, c.rule, c.hash, c.goals, store.Nanos(c.since)); err != nil {
				return err
			}
			if c.was == nil || c.was.place == c.place {
				continue
			}
			// The same moment is the same change, done again after a lost answer.
			if _, err := tx.Exec(`INSERT INTO changes (scorecard, entity, at, reason, was_state, was_level, was_score, state, level_id, score) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (scorecard, entity, at) DO NOTHING`,
				card, c.entity, store.Nanos(now), c.reason, string(c.was.state), c.was.level, c.was.score, string(c.state), c.level, c.score); err != nil {
				return err
			}
			if !c.tell {
				continue
			}
			// One that dropped before is told from where it was first.
			if _, err := tx.Exec(`INSERT INTO notices (scorecard, entity, owner, was_level, reason, first_at, last_at) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (scorecard, entity) DO UPDATE SET owner = excluded.owner, last_at = excluded.last_at`,
				card, c.entity, c.owner, c.was.level, c.reason, store.Nanos(now), store.Nanos(now)); err != nil {
				return err
			}
		}
		return nil
	})
}

// entities are the refs that have a result on card.
func (r *records) entities(ctx context.Context, card string) (map[string]bool, error) {
	out := map[string]bool{}
	err := r.db.Each(ctx, `SELECT entity FROM results WHERE scorecard = ?`, []any{card}, func(scan func(...any) error) error {
		var ref string
		err := scan(&ref)
		out[ref] = true
		return err
	})
	return out, err
}

// drop forgets the results on card of entities it is no longer for.
func (r *records) drop(ctx context.Context, card string, refs []string) error {
	if len(refs) == 0 {
		return nil
	}
	_, err := r.db.Exec(ctx, `DELETE FROM results WHERE scorecard = ? AND entity IN (`+marks(len(refs))+`)`, args([]any{card}, refs)...)
	return err
}

// forget drops the results on a scorecard that is gone. Its history stays
// until it is old: a file that can't be read for a while, or a permission
// taken away by mistake, looks the same.
func (r *records) forget(ctx context.Context, card string) error {
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		for _, table := range []string{"results", "sweeps", "asks", "notices"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE scorecard = ?`, card); err != nil {
				return err
			}
		}
		return nil
	})
}

// sweep is a scorecard applied to the whole catalog.
type sweep struct {
	rule string
	at   time.Time
}

func (r *records) sweeps(ctx context.Context) (map[string]sweep, error) {
	out := map[string]sweep{}
	err := r.db.Each(ctx, `SELECT scorecard, rule, at FROM sweeps`, nil, func(scan func(...any) error) error {
		var ref string
		var s sweep
		var at int64
		err := scan(&ref, &s.rule, &at)
		s.at = store.Time(at)
		out[ref] = s
		return err
	})
	return out, err
}

// asks are the scorecards to apply again, and when that was asked.
func (r *records) asks(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	err := r.db.Each(ctx, `SELECT scorecard, at FROM asks`, nil, func(scan func(...any) error) error {
		var ref string
		var at int64
		err := scan(&ref, &at)
		out[ref] = at
		return err
	})
	return out, err
}

// ask has card applied again, by whichever replica does the work.
func (r *records) ask(ctx context.Context, card string, now time.Time) error {
	_, err := r.db.Exec(ctx, `INSERT INTO asks (scorecard, at) VALUES (?, ?) ON CONFLICT (scorecard) DO NOTHING`, card, store.Nanos(now))
	return err
}

// answered drops what was asked at at.
func (r *records) answered(ctx context.Context, card string, at int64) error {
	_, err := r.db.Exec(ctx, `DELETE FROM asks WHERE scorecard = ? AND at = ?`, card, at)
	return err
}

// stands goes through every result on card.
func (r *records) stands(ctx context.Context, card string, one func(row)) error {
	return r.db.Each(ctx, `SELECT entity, state, level_id, score, checks, goals, since FROM results WHERE scorecard = ?`, []any{card}, func(scan func(...any) error) error {
		var w row
		var since int64
		err := scan(&w.entity, &w.state, &w.level, &w.score, &w.checks, &w.goals, &since)
		w.since = store.Time(since)
		if err == nil {
			one(w)
		}
		return err
	})
}

// total is how many entities are in a place.
type total struct {
	state state
	level string
	n     int
}

// swept keeps that card was applied to everything, and the day's totals.
func (r *records) swept(ctx context.Context, card string, s sweep) ([]total, error) {
	var out []total
	err := r.db.Tx(ctx, func(tx *store.Tx) error {
		out = nil
		if err := tx.Each(`SELECT state, level_id, COUNT(*) FROM results WHERE scorecard = ? GROUP BY state, level_id`, []any{card}, func(scan func(...any) error) error {
			var t total
			err := scan(&t.state, &t.level, &t.n)
			out = append(out, t)
			return err
		}); err != nil {
			return err
		}
		day := s.at.Format(time.DateOnly)
		if _, err := tx.Exec(`DELETE FROM totals WHERE scorecard = ? AND day = ?`, card, day); err != nil {
			return err
		}
		for _, t := range out {
			if _, err := tx.Exec(`INSERT INTO totals (scorecard, day, state, level_id, entities) VALUES (?, ?, ?, ?, ?)`, card, day, string(t.state), t.level, t.n); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO sweeps (scorecard, rule, at) VALUES (?, ?, ?) ON CONFLICT (scorecard) DO UPDATE SET rule = excluded.rule, at = excluded.at`, card, s.rule, store.Nanos(s.at))
		return err
	})
	return out, err
}

// purge drops what is older than keepFor, and facts no longer read.
func (r *records) purge(ctx context.Context, now time.Time) error {
	old := now.Add(-keepFor)
	for _, q := range []struct {
		sql string
		arg any
	}{
		{`DELETE FROM changes WHERE at < ?`, store.Nanos(old)},
		{`DELETE FROM totals WHERE day < ?`, old.Format(time.DateOnly)},
		{`DELETE FROM facts WHERE observed_at < ?`, store.Nanos(old)},
		{`DELETE FROM told WHERE at < ?`, store.Nanos(old)},
	} {
		if _, err := r.db.Exec(ctx, q.sql, q.arg); err != nil {
			return err
		}
	}
	return nil
}

// result is an entity's kept result on a scorecard.
type kept struct {
	card string
	row
}

// of are the results of an entity on every scorecard.
func (r *records) of(ctx context.Context, entity string) ([]kept, error) {
	var out []kept
	err := r.db.Each(ctx, `SELECT scorecard, state, level_id, score, checks, since FROM results WHERE entity = ?`, []any{entity}, func(scan func(...any) error) error {
		k, since := kept{}, int64(0)
		err := scan(&k.card, &k.state, &k.level, &k.score, &k.checks, &since)
		k.since = store.Time(since)
		out = append(out, k)
		return err
	})
	return out, err
}

// moved is a kept change.
type moved struct {
	at       time.Time
	reason   string
	from, to place
}

func (r *records) changes(ctx context.Context, card, entity string, limit int) ([]moved, error) {
	var out []moved
	err := r.db.Each(ctx, `SELECT at, reason, was_state, was_level, was_score, state, level_id, score FROM changes WHERE scorecard = ? AND entity = ? ORDER BY at DESC LIMIT ?`,
		[]any{card, entity, limit}, func(scan func(...any) error) error {
			var m moved
			var at int64
			err := scan(&at, &m.reason, &m.from.state, &m.from.level, &m.from.score, &m.to.state, &m.to.level, &m.to.score)
			m.at = store.Time(at)
			out = append(out, m)
			return err
		})
	return out, err
}

// factKey is a fact as one plugin tells it.
type factKey struct{ entity, name, plugin string }

// heard is a fact's value as its plugin sent it.
type heard struct {
	value      string // JSON
	observedAt time.Time
	url        string
}

// facts are the last values of names for refs.
func (r *records) facts(ctx context.Context, refs, names []string) (map[factKey]heard, error) {
	out := map[factKey]heard{}
	if len(refs) == 0 || len(names) == 0 {
		return out, nil
	}
	err := r.db.Each(ctx, `SELECT entity, name, plugin, value, observed_at, url FROM facts WHERE entity IN (`+marks(len(refs))+`) AND name IN (`+marks(len(names))+`)`,
		args(args(nil, refs), names), func(scan func(...any) error) error {
			var k factKey
			var h heard
			var at int64
			err := scan(&k.entity, &k.name, &k.plugin, &h.value, &at, &h.url)
			h.observedAt = store.Time(at)
			out[k] = h
			return err
		})
	return out, err
}

func (r *records) keepFacts(ctx context.Context, set map[factKey]heard, gone []factKey) error {
	if len(set) == 0 && len(gone) == 0 {
		return nil
	}
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		for k, h := range set {
			if _, err := tx.Exec(`INSERT INTO facts (entity, name, plugin, value, observed_at, url) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (entity, name, plugin) DO UPDATE SET value = excluded.value, observed_at = excluded.observed_at, url = excluded.url`,
				k.entity, k.name, k.plugin, h.value, store.Nanos(h.observedAt), h.url); err != nil {
				return err
			}
		}
		for _, k := range gone {
			if _, err := tx.Exec(`DELETE FROM facts WHERE entity = ? AND name = ? AND plugin = ?`, k.entity, k.name, k.plugin); err != nil {
				return err
			}
		}
		return nil
	})
}

// sources are what each plugin last said it offers.
func (r *records) sources(ctx context.Context) (map[string][]facts.Fact, error) {
	out := map[string][]facts.Fact{}
	err := r.db.Each(ctx, `SELECT plugin, facts FROM sources`, nil, func(scan func(...any) error) error {
		var name, b string
		if err := scan(&name, &b); err != nil {
			return err
		}
		var fs []facts.Fact
		if json.Unmarshal([]byte(b), &fs) == nil {
			out[name] = fs
		}
		return nil
	})
	return out, err
}

func (r *records) keepSources(ctx context.Context, all map[string][]facts.Fact) error {
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM sources`); err != nil {
			return err
		}
		for name, fs := range all {
			b, err := json.Marshal(append([]facts.Fact{}, fs...))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO sources (plugin, facts) VALUES (?, ?) ON CONFLICT (plugin) DO UPDATE SET facts = excluded.facts`, name, string(b)); err != nil {
				return err
			}
		}
		return nil
	})
}
