package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// page is an open page that waits for live updates, and the event it hears.
type page struct {
	heard   *samples
	open    atomic.Int64
	relists atomic.Int64 // told that it may have missed some
	lost    atomic.Int64 // streams core ended
	refused *samples
}

// watch holds one stream open until ctx ends, coming back as a browser does.
func (p *page) watch(ctx context.Context, base string, v *visitor) {
	last := ""
	for ctx.Err() == nil {
		id, err := p.stream(ctx, base, v, last)
		if ctx.Err() != nil {
			return
		}
		if id != "" {
			last = id
		}
		p.lost.Add(1)
		p.refused.add(0, err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (p *page) stream(ctx context.Context, base string, v *visitor, last string) (id string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_kigumi/events?watch=true", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Cookie", v.cookie)
	req.Header.Set("X-Forwarded-For", v.address)
	if last != "" {
		req.Header.Set("Last-Event-ID", last)
	}
	resp, err := (&http.Client{Transport: client.Transport}).Do(req) // no timeout: it stays open
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("answered %d", resp.StatusCode)
	}
	name := ""
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		l := sc.Text()
		if l == "" {
			name = ""
			continue
		}
		field, value, _ := strings.Cut(l, ": ")
		switch field {
		case "event":
			name = value
		case "id":
			id = value
		case "data":
			var e struct {
				Type   string    `json:"type"`
				Time   time.Time `json:"time"`
				Relist bool      `json:"relist"`
			}
			if json.Unmarshal([]byte(value), &e) != nil {
				continue
			}
			if name == "ready" {
				p.open.Add(1)
				defer p.open.Add(-1)
				if e.Relist {
					p.relists.Add(1)
				}
			} else if e.Type == eventType {
				p.heard.add(time.Since(e.Time), nil)
			}
		}
	}
	return id, sc.Err()
}

// openPages opens n pages, spread over the people, and waits until core has
// them all. close ends them.
func (b *bench) openPages(ctx context.Context, n int, people []*visitor) (p *page, close func(), err error) {
	p = &page{heard: &samples{}, refused: &samples{}}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	close = func() { cancel(); wg.Wait() }
	for i := range n {
		wg.Go(func() { p.watch(ctx, b.s.base, people[i%len(people)]) })
	}
	err = until(ctx, fmt.Sprintf("%d live pages", n), 30*time.Second, func() error {
		if open := p.open.Load(); open < int64(n) {
			return fmt.Errorf("%d are open; refused: %v", open, p.refused.reasons())
		}
		return nil
	})
	if err != nil {
		close()
	}
	return p, close, err
}

// settle waits until all n pages are open and none heard anything for a
// second, for half a minute at most: one that core cut off comes back after a
// second, and then gets what it missed.
func (p *page) settle(ctx context.Context, n int) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for was := -1; ctx.Err() == nil; {
		now := p.heard.count()
		if p.open.Load() < int64(n) {
			now = -1
		} else if now == was {
			return
		}
		was = now
		time.Sleep(time.Second)
	}
}

func refs(people []*visitor) (out []string) {
	for _, v := range people {
		out = append(out, "user:default/"+v.name)
	}
	return out
}

func (b *bench) livePhase(ctx context.Context) error {
	n := min(b.o.live, len(b.people)*perAccount)
	say("%d open pages wait for live updates", n)
	idle := resident(b.s.pids())["core"]
	p, done, err := b.openPages(ctx, n, b.people)
	if err != nil {
		return err
	}
	defer done()
	const events = 20
	before, t := cpu(b.s.pids()), time.Now()
	sent := published{}
	// An event names 20 people at most here, so that everyone hears one.
	for i := range events {
		for group := range chunks(b.people, 20) {
			got, err := b.s.publish(ctx, publish{N: 1, To: refs(group), Run: fmt.Sprintf("live-%d", i)})
			if err != nil {
				return err
			}
			sent.Accepted, sent.Refused, sent.Why = sent.Accepted+got.Accepted, sent.Refused+got.Refused, append(sent.Why, got.Why...)
		}
		time.Sleep(250 * time.Millisecond)
	}
	p.settle(ctx, n)
	if sent.Refused > 0 {
		return fmt.Errorf("core refused %d events: %v", sent.Refused, sent.Why[0])
	}
	b.r.requests("live", fmt.Sprintf("update to %d open pages", n), p.heard, time.Since(t))
	b.r.busy("live", before, cpu(b.s.pids()), time.Since(t))
	b.r.count("live.pages", float64(n))
	b.r.count("live.coreMB", (resident(b.s.pids())["core"]-idle)/(1<<20))
	b.r.goal(fmt.Sprintf("%d open pages: 95 of 100 hear of a change within 1 s", n), p.heard.at(.95), time.Second)
	b.r.none(fmt.Sprintf("%d open pages: no update goes missing", n), n*events-p.heard.count())
	return nil
}

// eventsPhase raises a stream of events to ten open pages, then sends as many
// as it can at once.
func (b *bench) eventsPhase(ctx context.Context) error {
	const pages = 10
	admin := b.people[:1]
	p, done, err := b.openPages(ctx, pages, admin)
	if err != nil {
		return err
	}
	defer done()
	for _, step := range []struct{ n, rate int }{{500, 100}, {2500, 500}, {4500, 900}, {5000, 0}} {
		name := fmt.Sprintf("%d a second", step.rate)
		if step.rate == 0 {
			name = fmt.Sprintf("%d at once", step.n)
		}
		say("events: %s", name)
		p.heard.reset()
		lost, relists := p.lost.Load(), p.relists.Load()
		before, t := cpu(b.s.pids()), time.Now()
		got, err := b.s.publish(ctx, publish{N: step.n, PerSecond: step.rate, To: refs(admin), Run: fmt.Sprint("rate-", step.rate)})
		if err != nil {
			return err
		}
		p.settle(ctx, pages)
		key := fmt.Sprintf("events.%d", step.rate)
		b.r.requests(key, "event to an open page, "+name, p.heard, time.Since(t))
		b.r.busy(key, before, cpu(b.s.pids()), time.Since(t))
		b.r.count(key+".refused", float64(got.Refused))
		b.r.count(key+".streamsEnded", float64(p.lost.Load()-lost))
		b.r.count(key+".relists", float64(p.relists.Load()-relists))
		missing := got.Accepted*pages - p.heard.count()
		b.r.count(key+".missing", float64(missing))
		if step.rate > 0 {
			b.r.goal("Events, "+name+": 95 of 100 heard within 1 s", p.heard.at(.95), time.Second)
			b.r.none("Events, "+name+": none refused or missing", got.Refused+missing)
		} else {
			// Pages that fall behind are cut off and come back: they get
			// what they missed, or are told to ask for everything again.
			if p.relists.Load() > relists {
				missing = 0
			}
			b.r.none("Events, "+name+": none goes missing unnoticed", missing)
		}
	}
	return nil
}
