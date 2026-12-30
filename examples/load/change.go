package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	refresh = 10 * time.Second // how often the catalog reads its sources, its default
	shown   = 5 * time.Second  // how soon after that a change shows
)

var marked = regexp.MustCompile(`^  description: (?:Change \d+\. )?`)

// change changes the description of at most n entities, a file at a time as
// a team's commit would, and answers how many, and the last one's ref.
func (c *company) change(dir string, n, mark int) (changed int, last string, err error) {
	for _, t := range c.teams {
		if changed == n {
			break
		}
		name := filepath.Join(dir, "catalog", t.name+".yaml")
		text, err := os.ReadFile(name)
		if err != nil {
			return changed, last, err
		}
		var out bytes.Buffer
		kind := ""
		ref := ""
		for l := range strings.Lines(string(text)) {
			if v, ok := strings.CutPrefix(l, "kind: "); ok {
				kind = strings.ToLower(strings.TrimSpace(v))
			} else if v, ok := strings.CutPrefix(l, "  name: "); ok {
				ref = kind + "/" + namespace + "/" + strings.TrimSpace(v)
			} else if changed < n && marked.MatchString(l) {
				l = marked.ReplaceAllString(l, fmt.Sprintf("  description: Change %d. ", mark))
				changed, last = changed+1, ref
			}
			out.WriteString(l)
		}
		// Written whole, so that the catalog never reads half a file.
		if err := os.WriteFile(name+".new", out.Bytes(), 0o644); err != nil {
			return changed, last, err
		}
		if err := os.Rename(name+".new", name); err != nil {
			return changed, last, err
		}
	}
	return changed, last, nil
}

// shows waits until ref has the change mark on every replica, as an admin
// sees it.
func (b *bench) shows(ctx context.Context, ref string, mark int) (time.Duration, error) {
	t := time.Now()
	err := b.s.every(ctx, "the change shows", 3*time.Minute, func(r *replica) error {
		_, err := b.people[0].get(ctx, "http://"+r.address, "/api/_cap/catalog.v1/entities/"+ref, fmt.Sprintf("Change %d. ", mark))
		return err
	})
	return time.Since(t), err
}

func (b *bench) changePhase(ctx context.Context) error {
	for i, n := range []int{1, 1000} {
		// Those asked for that have a goal: the most up to 200.
		people := 0
		for _, p := range b.o.people {
			if p <= 200 {
				people = max(people, p)
			}
		}
		say("changing up to %s while %d people use it", many(n, "entity", "entities"), people)
		if err := b.arrive(ctx, people); err != nil {
			return err
		}
		c, cancel := context.WithCancel(ctx)
		done := make(chan *using)
		before, t := cpu(b.s.pids()), time.Now()
		go func() { done <- b.use(c, people) }()
		time.Sleep(thinkMost)
		changed, last, err := b.c.change(filepath.Join(b.s.dir, "company"), n, i+1)
		took := time.Duration(0)
		if err == nil {
			took, err = b.shows(ctx, last, i+1)
		}
		time.Sleep(shown) // plugins that heard of it now read it
		cancel()
		u := <-done
		if err != nil {
			return err
		}
		key := fmt.Sprintf("change.%d", n)
		b.r.set(key+".shows", took)
		b.r.count(key+".entities", float64(changed))
		u.report(b.r, key+".people", fmt.Sprintf("%d changed, %d people", changed, people))
		b.r.busy(key, before, cpu(b.s.pids()), time.Since(t))
		b.r.goal(fmt.Sprintf("%d changed: shows within %s of being read, which is every %s", changed, span(shown), span(refresh)), took, refresh+shown)
		b.r.goal(fmt.Sprintf("%d changed: 95 of 100 pages and searches within %s meanwhile", changed, span(slowest)), u.pages.at(.95), slowest)
		b.r.none(fmt.Sprintf("%d changed: no request fails meanwhile", changed), u.all.failures())
	}
	return nil
}

// memoryPhase changes the catalog again and again: what kigumi takes must
// stop growing.
func (b *bench) memoryPhase(ctx context.Context) error {
	say("changing the catalog %d times, to see whether memory keeps growing", b.o.rounds)
	var after []float64
	for i := range b.o.rounds {
		mark := 100 + i
		_, last, err := b.c.change(filepath.Join(b.s.dir, "company"), 1, mark)
		if err != nil {
			return err
		}
		if _, err := b.shows(ctx, last, mark); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
		total := 0.0
		for name, v := range resident(b.s.pids()) {
			total += v
			b.r.series("memory.rounds."+name, v)
		}
		after = append(after, total)
	}
	half := len(after) / 2
	b.r.ratio("Memory after the last of the changes, against half way", after[len(after)-1]/after[half], 1.10)
	return nil
}
