package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
)

// Times, changed by tests.
var (
	// resync is how often what is held is checked against a list: Argo CD
	// drops changes a slow reader is behind on.
	resync = 5 * time.Minute
	// settle is how long what the list has and the stream did not tell is
	// waited for, before it is read by itself.
	settle = 2 * time.Second
	// streamFor is how long a stream is kept before it is opened again,
	// with the token as it is then.
	streamFor = 30 * time.Minute
	// downAfter is how long the last Applications read are answered while
	// Argo CD can't be, so its restart goes unseen.
	downAfter = 30 * time.Second
	retryMin  = time.Second
	retryMax  = 30 * time.Second
)

// key names an Application in one Argo CD.
type key struct{ namespace, name string }

func (k key) String() string { return k.namespace + "/" + k.name }

func (a *application) key() key { return key{a.Metadata.Namespace, a.Metadata.Name} }

// project is the Application's project; Argo CD's is default when unset.
func (a *application) project() string { return cmp.Or(a.Spec.Project, "default") }

// url is the Application's page in the Argo CD at base.
func (a *application) url(base string) string {
	return base + "/applications/" + a.Metadata.Namespace + "/" + a.Metadata.Name
}

// state is what an answer about a is made of: a change that leaves it as it
// is, such as Argo CD having looked again, concerns nobody.
func (a *application) state() string {
	last := int64(-1)
	for _, h := range a.Status.History {
		last = max(last, h.ID)
	}
	op := ""
	if o := a.Status.OperationState; o != nil {
		op = o.Phase + o.StartedAt.UTC().String() + o.Message
	}
	declared := "" // a commit that changes nothing here concerns nobody
	if a.Status.Sync.Status == "OutOfSync" {
		declared = fmt.Sprint(a.Status.Sync.Revision, a.Status.Sync.Revisions)
	}
	return fmt.Sprintf("%q", []any{a.Spec.Project, a.Status.Sync.Status, declared, a.Status.Health.Status, a.Status.Health.Message, last, op, a.Status.Summary.Images})
}

// held is an Application with when it was read.
type held struct {
	*application
	at time.Time
}

// argoServer is one Argo CD, with the Applications last read from it.
type argoServer struct {
	id     string
	title  string
	public string // where people open it
	client *client
	// changed is told of each Application whose state changed, and loaded
	// of the first list: set before run.
	changed func(srv *argoServer, a *application)
	loaded  func(srv *argoServer)
	now     func() time.Time

	mu       sync.RWMutex
	apps     map[string]map[string]held // by name, then namespace
	gone     map[key]time.Time          // deleted since the last check
	read     bool                       // every Application was read once
	err      error                      // why they can't be read now, nil when they can
	failing  time.Time                  // since when
	lastSync time.Time                  // when they were last checked to be all
	heard    bool                       // the stream open now has told something
}

// down says why the server's Applications can't be answered, nil when they
// can.
func (srv *argoServer) down() error {
	srv.mu.RLock()
	defer srv.mu.RUnlock()
	switch {
	case !srv.read && srv.err == nil:
		return errors.New("its applications are still loading")
	case srv.err != nil && (!srv.read || srv.now().Sub(srv.failing) >= downAfter):
		return srv.err
	}
	return nil
}

// count is how many Applications are held.
func (srv *argoServer) count() int {
	srv.mu.RLock()
	defer srv.mu.RUnlock()
	n := 0
	for _, m := range srv.apps {
		n += len(m)
	}
	return n
}

// named are the Applications called name, in namespace unless it is "", of
// a project any of patterns takes.
func (srv *argoServer) named(namespace, name string, patterns []string) []*application {
	srv.mu.RLock()
	defer srv.mu.RUnlock()
	var out []*application
	for ns, a := range srv.apps[name] {
		if namespace != "" && ns != namespace {
			continue
		}
		if slices.ContainsFunc(patterns, func(p string) bool { return glob.Match(p, a.project()) }) {
			out = append(out, a.application)
		}
	}
	return out
}

// run keeps the Applications as Argo CD has them until ctx ends, one
// stream after another.
func (srv *argoServer) run(ctx context.Context) {
	backoff := retryMin
	for ctx.Err() == nil {
		start := time.Now()
		err := srv.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			backoff = retryMin
			continue
		}
		srv.fail(err)
		if time.Since(start) > time.Minute {
			backoff = retryMin
		}
		sleep(ctx, jitter(backoff))
		backoff = min(backoff*2, retryMax)
	}
}

// session keeps a stream open for streamFor. The stream tells every
// Application there is, then each change. It does not tell where the one
// ends and the other begins, and a change made in between is lost: a list,
// at the start and every resync, tells what is missing.
func (srv *argoServer) session(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(ctx, jitter(streamFor))
	defer cancel()
	opened := srv.now()
	srv.mu.Lock()
	srv.heard = false
	srv.mu.Unlock()
	ended := make(chan error, 1)
	go func() {
		ended <- srv.client.stream(sctx, srv.apply)
		cancel()
	}()
	// The first list may be from before the stream hears changes, so a
	// second one follows once it does.
	err, wait := srv.check(sctx, opened), settle
	for err == nil && sctx.Err() == nil {
		if sleep(sctx, jitter(wait)); sctx.Err() == nil {
			err, wait = srv.check(sctx, opened), resync
		}
	}
	due := errors.Is(sctx.Err(), context.DeadlineExceeded)
	streamDown := sctx.Err() != nil
	cancel()
	if serr := <-ended; streamDown {
		err = serr // the check failed because the stream did
	}
	if due {
		return nil
	}
	return err
}

// fail notes why the Applications can't be read now.
func (srv *argoServer) fail(err error) {
	srv.mu.Lock()
	if srv.err == nil {
		srv.failing = srv.now()
	}
	srv.err = err
	srv.mu.Unlock()
	attrs := []any{"argocd", srv.id, "err", err}
	if ae := (*argoError)(nil); errors.As(err, &ae) && ae.status != 0 && ae.err.Error() != "" {
		attrs = append(attrs, "answer", ae.err)
	}
	slog.Warn("can't read applications; trying again", attrs...)
}

// apply takes one change of the stream.
func (srv *argoServer) apply(ev watchEvent) {
	a := &ev.Application
	k := a.key()
	srv.mu.Lock()
	srv.heard = true
	old, had := srv.apps[k.name][k.namespace]
	if had && older(a, old.application) {
		srv.mu.Unlock()
		return
	}
	differs := true
	if ev.Type == "DELETED" {
		srv.gone[k] = srv.now()
		if differs = had; had {
			srv.remove(k)
		}
	} else {
		differs = !had || old.state() != a.state()
		srv.put(a)
	}
	tell := differs && srv.read // else loaded tells of all
	srv.mu.Unlock()
	if tell {
		srv.changed(srv, a)
	}
}

// put and remove change what is held; srv.mu is.
func (srv *argoServer) put(a *application) {
	k := a.key()
	if srv.apps[k.name] == nil {
		srv.apps[k.name] = map[string]held{}
	}
	srv.apps[k.name][k.namespace] = held{a, srv.now()}
}

func (srv *argoServer) remove(k key) {
	delete(srv.apps[k.name], k.namespace)
	if len(srv.apps[k.name]) == 0 {
		delete(srv.apps, k.name)
	}
}

// older is whether a was read before b was, by their resource versions,
// which Argo CD compares as numbers too.
func older(a, b *application) bool {
	x, err1 := strconv.ParseUint(a.Metadata.ResourceVersion, 10, 64)
	y, err2 := strconv.ParseUint(b.Metadata.ResourceVersion, 10, 64)
	return err1 == nil && err2 == nil && x < y && a.Metadata.UID == b.Metadata.UID
}

// check compares what is held with a list, reads what the stream did not
// tell since it opened, and forgets what is no longer there.
func (srv *argoServer) check(ctx context.Context, opened time.Time) error {
	asked := srv.now()
	listed, err := srv.client.list(ctx)
	if err != nil {
		return err
	}
	behind := srv.behind(listed, opened, asked)
	for since := time.Now(); len(behind) > 0 && time.Since(since) < settle; {
		sleep(ctx, settle/20)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now := srv.behind(listed, opened, asked)
		if len(now) < len(behind) {
			since = time.Now()
		}
		behind = now
	}
	srv.mu.RLock()
	heard := srv.heard
	srv.mu.RUnlock()
	if len(behind) > 0 && !heard {
		return errors.New("its stream of applications tells nothing: a proxy in between may be holding it back")
	}
	for _, k := range behind {
		a, err := srv.client.one(ctx, k)
		if err != nil {
			return err
		}
		if a != nil && a.key() == k {
			srv.apply(watchEvent{Type: "MODIFIED", Application: *a})
		}
	}

	has := map[key]bool{}
	for _, a := range listed {
		has[a.key()] = true
	}
	var removed []*application
	srv.mu.Lock()
	for _, m := range srv.apps {
		for _, a := range m {
			if !has[a.key()] && !a.at.After(asked) {
				removed = append(removed, a.application)
			}
		}
	}
	for _, a := range removed {
		srv.remove(a.key())
	}
	first := !srv.read
	srv.gone = map[key]time.Time{}
	srv.read, srv.err, srv.failing, srv.lastSync = true, nil, time.Time{}, srv.now()
	srv.mu.Unlock()
	if first {
		srv.loaded(srv)
		return nil
	}
	for _, a := range removed {
		srv.changed(srv, a)
	}
	return nil
}

// behind are the listed Applications that are not held as they are listed,
// or that the stream opened has not told yet.
func (srv *argoServer) behind(listed []*application, opened, asked time.Time) []key {
	srv.mu.RLock()
	defer srv.mu.RUnlock()
	var out []key
	for _, a := range listed {
		k := a.key()
		h, held := srv.apps[k.name][k.namespace]
		switch {
		case held && h.at.After(asked): // newer than the list
		case held && !h.at.Before(opened) && h.brief() == a.brief():
		case !held && srv.gone[k].After(asked): // deleted since
		default:
			out = append(out, k)
		}
	}
	return out
}

// brief is the part of the state a list tells too.
func (a *application) brief() string {
	op := ""
	if o := a.Status.OperationState; o != nil {
		op = o.Phase + o.StartedAt.UTC().String()
	}
	return a.Status.Sync.Status + "|" + a.Status.Health.Status + "|" + op
}

func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()*0.2-0.1)*float64(d))
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
