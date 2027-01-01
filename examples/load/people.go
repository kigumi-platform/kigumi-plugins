package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// A person reads for this long between two pages.
	thinkLeast, thinkMost = time.Second, 3 * time.Second
	requestTimeout        = 15 * time.Second
	// perAccount is how many open pages may wait for live updates for one
	// person: core's own limit.
	perAccount = 10
)

// visitor is a person who is signed in.
type visitor struct {
	name, cookie string
	address      string   // of their computer, which rate limits go by
	owns         []string // components of their team, or of anyone for an admin
	admin        bool
	arrived      bool // has opened the catalog
}

// client is everyone's: a browser keeps its connections, so do they.
var client = &http.Client{
	Timeout:       requestTimeout,
	Transport:     &http.Transport{MaxIdleConns: 4000, MaxIdleConnsPerHost: 4000, IdleConnTimeout: time.Minute},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// accountsFor are the people who sign in: the admins, and enough others for
// the most at once and for the live pages. In a small company there are fewer,
// and some use it in two browsers.
func accountsFor(c *company, o options) []string {
	var out []string
	for i := range admins {
		out = append(out, fmt.Sprintf(admin, i))
	}
	for i := range min(c.people, max(slices.Max(o.people)*9/10, o.live/perAccount)) {
		out = append(out, fmt.Sprintf(person, i))
	}
	return out
}

func signInAll(ctx context.Context, s *server, r *report, accounts []string, c *company) ([]*visitor, error) {
	owns := map[string][]string{}
	for _, t := range c.teams {
		for _, m := range t.members {
			owns[m] = t.owns
		}
	}
	took := &samples{}
	out := make([]*visitor, len(accounts))
	index := make([]int, len(accounts))
	for i := range index {
		index[i] = i
	}
	began := time.Now()
	err := each(index, 4, func(i int) error {
		t := time.Now()
		v := &visitor{name: accounts[i], address: fmt.Sprintf("10.0.%d.%d", i/250, 1+i%250), owns: owns[accounts[i]], admin: i < admins}
		if v.admin {
			v.owns = c.components
		}
		err := v.signIn(ctx, s.base)
		took.add(time.Since(t), err)
		out[i] = v
		return err
	})
	r.requests("signIn", "sign in", took, time.Since(began))
	return out, err
}

var (
	formAction = regexp.MustCompile(`<form[^>]*action="([^"]*)"`)
	loginField = regexp.MustCompile(`name="login" value="([^"]*)"`)
)

// signIn signs v in through the page a person uses, and keeps the cookies of
// their session.
func (v *visitor) signIn(ctx context.Context, base string) error {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: requestTimeout, Transport: client.Transport}
	do := func(method, address string, form url.Values) (*url.URL, string, error) {
		req, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(form.Encode()))
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("X-Forwarded-For", v.address)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		resp, err := c.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.Request.URL, string(b), err
	}
	at, page, err := do("GET", base+"/_kigumi/login?provider=auth-basic&next=/home/", nil)
	if err != nil {
		return err
	}
	action, login := formAction.FindStringSubmatch(page), loginField.FindStringSubmatch(page)
	if action == nil || login == nil {
		return errors.New("the sign-in page has no form")
	}
	to, err := at.Parse(html.UnescapeString(action[1]))
	if err != nil {
		return err
	}
	if _, _, err := do("POST", to.String(), url.Values{"username": {v.name}, "password": {password}, "login": {html.UnescapeString(login[1])}}); err != nil {
		return err
	}
	_, me, err := do("GET", base+"/_kigumi/me", nil)
	if err != nil {
		return err
	}
	if !strings.Contains(me, "user:default/"+v.name) {
		return fmt.Errorf("%s is not signed in", v.name)
	}
	u, _ := url.Parse(base)
	var cookies []string
	for _, k := range jar.Cookies(u) {
		cookies = append(cookies, k.Name+"="+k.Value)
	}
	v.cookie = strings.Join(cookies, "; ")
	return nil
}

// get reads path as v, and fails unless it answers 200 with want in it.
func (v *visitor) get(ctx context.Context, base, path, want string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Cookie", v.cookie)
	req.Header.Set("X-Forwarded-For", v.address)
	resp, err := client.Do(req)
	if err != nil {
		if e := (*url.Error)(nil); errors.As(err, &e) {
			err = e.Err // without the address, so that alike ones count together
		}
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	switch {
	case err != nil:
		return "", err
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("answered %d", resp.StatusCode)
	case !strings.Contains(string(b), want):
		return "", errors.New("answered another page")
	}
	return string(b), nil
}

// visit is something people do, and how often of 100 times.
type visit struct {
	name, label string
	often       int
	path        func(v *visitor, r *rand.Rand) string
	want        string
}

const shell = "<kigumi-shell"

var visits = []visit{
	{"list", "catalog list", 15, func(v *visitor, r *rand.Rand) string {
		return "/catalog/?kind=" + []string{"component", "api", "system", "resource", "group"}[r.IntN(5)]
	}, shell},
	{"search", "catalog search", 15, func(v *visitor, r *rand.Rand) string {
		return "/catalog/?q=" + words[r.IntN(len(words))]
	}, shell},
	{"find", "find box, one key", 15, func(v *visitor, r *rand.Rand) string {
		w := words[r.IntN(len(words))]
		return "/api/_cap/picker.v1@catalog/pickers/entity?q=" + w[:2+r.IntN(len(w)-2)]
	}, "items"},
	{"entity", "entity page", 20, func(v *visitor, r *rand.Rand) string {
		return "/catalog/" + v.owns[r.IntN(len(v.owns))]
	}, shell},
	{"docs", "docs page", 10, func(v *visitor, r *rand.Rand) string {
		return fmt.Sprintf("/docs/kigumi-system/handbook/page-%03d", 1+r.IntN(19))
	}, shell},
	{"docsSearch", "docs search", 5, func(v *visitor, r *rand.Rand) string {
		return "/docs/kigumi-system/handbook/-/search?q=" + words[r.IntN(len(words))]
	}, ""},
	{"scorecards", "Scorecards page", 5, func(v *visitor, r *rand.Rand) string {
		return "/api/scorecards/overview?by=" + []string{"system", "domain", "owner"}[r.IntN(3)]
	}, `"checkedAt"`},
	{"endOfLife", "End of life page", 5, func(v *visitor, r *rand.Rand) string {
		return "/api/end-of-life/overview?show=" + []string{"software", "software", "entities", "unknown"}[r.IntN(4)]
	}, `"complete":true`},
	{"security", "Security page", 5, func(v *visitor, r *rand.Rand) string {
		return "/api/security/overview?show=" + []string{"services", "services", "problems", "notScanned"}[r.IntN(4)]
	}, `"complete":true`},
	{"inbox", "notifications", 5, func(*visitor, *rand.Rand) string { return "/notifications/" }, shell},
}

func pick(r *rand.Rand) *visit {
	n := r.IntN(100)
	for i := range visits {
		if n -= visits[i].often; n < 0 {
			return &visits[i]
		}
	}
	return &visits[0]
}

// using is people at work: what each kind of page took, and all together.
type using struct {
	all     *samples
	pages   *samples // all but the menu, which is quick and often asked for
	by      map[string]*samples
	members *samples // what those who see part of the catalog waited
	began   time.Time
}

// person is the i-th of those who use it at once: one in ten is an admin, who
// sees everything; the others see what their team may.
func (b *bench) person(i int) *visitor {
	if i%10 == 0 {
		return b.people[i/10%admins]
	}
	return b.people[admins+(i-i/10-1)%(len(b.people)-admins)]
}

// arrive has those of n people who were not there yet open the catalog, all
// within a few seconds. This is when kigumi works out what each may see, so
// it is measured apart from what they do next.
func (b *bench) arrive(ctx context.Context, n int) error {
	var wg sync.WaitGroup
	first, began, before, count := &samples{}, time.Now(), cpu(b.s.pids()), 0
	for i := range n {
		v := b.person(i)
		if v.arrived {
			continue
		}
		v.arrived = true
		count++
		wg.Go(func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(rand.N(thinkMost)):
			}
			t := time.Now()
			_, err := v.get(ctx, b.s.base, "/catalog/", shell)
			first.add(time.Since(t), err)
		})
	}
	wg.Wait()
	if count == 0 || ctx.Err() != nil {
		return ctx.Err()
	}
	key, label := fmt.Sprintf("arrive.%d", n), fmt.Sprintf("first page of %d people", count)
	b.r.requests(key, label, first, time.Since(began))
	b.r.busy(key, before, cpu(b.s.pids()), time.Since(began))
	if n <= 200 {
		b.r.goal(fmt.Sprintf("%d people arrive within %s: 95 of 100 have their first page within %s", count, span(thinkMost), span(slowestFirst)), first.at(.95), slowestFirst)
		b.r.none(fmt.Sprintf("%d people arrive: no request fails", count), first.failures())
	}
	return nil
}

// use has n people use kigumi until ctx ends: they open a page, with the menu
// the shell asks for, read it, and open another.
func (b *bench) use(ctx context.Context, n int) *using {
	u := &using{all: &samples{}, pages: &samples{}, members: &samples{}, by: map[string]*samples{"menu": {}}, began: time.Now()}
	for _, v := range visits {
		u.by[v.name] = &samples{}
	}
	var wg sync.WaitGroup
	for i := range n {
		v := b.person(i)
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(i), uint64(n)))
			pause := func(d time.Duration) bool {
				select {
				case <-ctx.Done():
					return false
				case <-time.After(d):
					return true
				}
			}
			ask := func(name, path, want string) {
				t := time.Now()
				_, err := v.get(ctx, b.s.base, path, want)
				if ctx.Err() != nil {
					return // cut short by the end, not by kigumi
				}
				took := time.Since(t)
				u.by[name].add(took, err)
				u.all.add(took, err)
				if name != "menu" {
					u.pages.add(took, err)
				}
				if !v.admin {
					u.members.add(took, err)
				}
			}
			if !pause(rand.N(thinkMost)) { // not all at the same moment
				return
			}
			for {
				w := pick(r)
				ask(w.name, w.path(v, r), w.want)
				if w.want == shell {
					ask("menu", "/_kigumi/nav", "")
				}
				if !pause(thinkLeast + time.Duration(r.Int64N(int64(thinkMost-thinkLeast)))) {
					return
				}
			}
		})
	}
	wg.Wait()
	return u
}

// report writes what people met under key.
func (u *using) report(r *report, key, label string) {
	took := time.Since(u.began)
	r.requests(key, label, u.all, took)
	r.requests(key+".pages", "  pages and searches", u.pages, took)
	r.requests(key+".members", "  of them, team members", u.members, took)
	for _, v := range visits {
		r.requests(key+"."+v.name, "  "+v.label, u.by[v.name], took)
	}
	r.requests(key+".menu", "  menu", u.by["menu"], took)
}

const (
	slowest      = 300 * time.Millisecond
	slowestFirst = 3 * time.Second
)

func (b *bench) usePhase(ctx context.Context) error {
	for _, n := range b.o.people {
		say("%d people at once, for %s", n, span(b.o.each))
		if err := b.arrive(ctx, n); err != nil {
			return err
		}
		before := cpu(b.s.pids())
		t := time.Now()
		c, cancel := context.WithTimeout(ctx, b.o.each)
		u := b.use(c, n)
		cancel()
		key := fmt.Sprintf("people.%d", n)
		u.report(b.r, key, fmt.Sprintf("%d people", n))
		b.r.busy(key, before, cpu(b.s.pids()), time.Since(t))
		if n <= 200 {
			b.r.goal(fmt.Sprintf("%d people: 95 of 100 pages and searches within %s", n, span(slowest)), u.pages.at(.95), slowest)
			b.r.none(fmt.Sprintf("%d people: no request fails", n), u.all.failures())
		}
	}
	return nil
}
