package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
)

const (
	topicMissing  = "secret-missing"
	topicExpiring = "secret-expiring"
	syncEvery     = 2 * time.Second
	// recheckSoon is when a store that could not be checked is again.
	recheckSoon = time.Minute
	maxTold     = 10 // secrets one notification names
)

// topics are the manifest's notifications.
var topics = []map[string]any{
	{"id": topicMissing, "title": "Secret missing",
		"description": "A secret that something uses is missing from your team's SecretStore, or was deleted"},
	{"id": topicExpiring, "title": "Secret expires soon",
		"description": "A secret in your team's SecretStore expires soon, has expired or is past its rotation date"},
}

// seen is what the owners were last told of each secret, by store, kept in
// a file so that a restart tells nobody twice. It holds names, never values.
type seen struct {
	path string
	mu   sync.Mutex
	by   map[string]map[string]string // store -> key and property -> condition
}

const seenFile = "seen.json"

func openSeen(dir string) (*seen, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the data directory: %w", err)
	}
	sn := &seen{path: filepath.Join(dir, seenFile), by: map[string]map[string]string{}}
	b, err := os.ReadFile(sn.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return sn, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &sn.by); err != nil || sn.by == nil {
		slog.Warn("cannot read what owners were told; they can be told again", "file", sn.path, "err", err)
		sn.by = map[string]map[string]string{}
	}
	return sn, nil
}

func (sn *seen) get(store string) map[string]string {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	return sn.by[store]
}

// set replaces what is kept of a store; nil forgets it.
func (sn *seen) set(store string, m map[string]string) error {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	if m == nil {
		if _, ok := sn.by[store]; !ok {
			return nil
		}
		delete(sn.by, store)
	} else {
		sn.by[store] = m
	}
	b, err := json.Marshal(sn.by)
	if err != nil {
		return err
	}
	tmp := sn.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, sn.path)
}

func (sn *seen) stores() []string {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	var out []string
	for st := range sn.by {
		out = append(out, st)
	}
	return out
}

// watched is what the background work last saw.
type watched struct {
	ctl *controller.Controller
	mu  sync.Mutex
	// of is each store's place and uses when it was last queued.
	of map[string]string
	// counts are each store's secrets by state, for the metrics.
	counts map[string]counted
}

type counted struct {
	connection, state string
	secrets           map[string]int
}

func (wd *watched) init(s *server) {
	wd.of, wd.counts = map[string]string{}, map[string]counted{}
	wd.ctl = controller.New("stores", s.reconcile, controller.Options{Workers: 2})
}

// watch checks the stores and the secrets entities name, when the catalog
// changes and every so often, until ctx ends.
func (s *server) watch(ctx context.Context) {
	w := catalog.NewWatcher(s.core, s.token, catalog.WatcherOptions{})
	w.On(nil, func(c catalog.Change) {
		if s.last.Load().concerns(c) {
			s.index.Invalidate()
		}
	})
	var wg sync.WaitGroup
	for _, run := range []func(context.Context){w.Run, s.watched.ctl.Run, s.events.Run, s.status.Run, s.audit.Run} {
		wg.Go(func() { run(ctx) })
	}
	t := time.NewTicker(syncEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		s.sync(ctx)
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	wg.Wait()
}

// sync queues the stores that changed, or whose uses did, and forgets those
// that are gone.
func (s *server) sync(ctx context.Context) {
	if ps := s.backends.connections(ctx).problems(); ps != "" {
		s.health.SetStatus("Connections", health.False, "Problems", ps)
	} else {
		s.health.SetStatus("Connections", health.True, "Listed", "")
	}
	s.health.SetSeverity("Connections", catalog.SeverityWarning)
	x, complete := s.index.Load(ctx)
	if !complete {
		return // what is missing can still come
	}
	wd := &s.watched
	wd.mu.Lock()
	defer wd.mu.Unlock()
	for ref, st := range x.stores {
		b, _ := json.Marshal([]any{st.place, s.named(x, ref)})
		if wd.of[ref] != string(b) {
			wd.of[ref] = string(b)
			wd.ctl.Enqueue(ref)
		}
	}
	for ref := range wd.of {
		if x.stores[ref] == nil {
			delete(wd.of, ref)
			delete(wd.counts, ref)
			s.status.Clear(ref)
		}
	}
	for _, ref := range s.seen.stores() {
		if x.stores[ref] == nil {
			if err := s.seen.set(ref, nil); err != nil {
				slog.Warn("cannot keep what owners were told", "err", err)
			}
		}
	}
	s.metrics.stores.Reset()
	s.metrics.secrets.Reset()
	for _, c := range wd.counts {
		s.metrics.stores.WithLabelValues(c.connection, c.state).Inc()
		for state, n := range c.secrets {
			s.metrics.secrets.WithLabelValues(c.connection, state).Add(float64(n))
		}
	}
}

// named are the secrets of a store that entities name one by one, sorted.
func (s *server) named(x *index, store string) []secretstore.Name {
	var out []secretstore.Name
	for _, e := range x.uses[store] {
		for _, r := range e.Refs {
			if r.Store == store {
				out = append(out, secretstore.Name{Key: r.Key, Property: r.Prop})
			}
		}
	}
	slices.SortFunc(out, func(a, b secretstore.Name) int {
		return strings.Compare(a.Key+"\x00"+a.Property, b.Key+"\x00"+b.Property)
	})
	return slices.Compact(out)
}

// conditionOf is what an owner is told of: the warning, else the state.
func conditionOf(v secretView) string {
	if v.Warning != "" {
		return v.Warning
	}
	return v.State
}

func topicOf(condition string) string {
	switch condition {
	case secretstore.Missing, secretstore.Deleted, secretstore.PropertyMissing:
		return topicMissing
	case expiring, expired, rotationOverdue:
		return topicExpiring
	}
	return ""
}

// reconcile checks one store and the secrets named in it, reports its
// status, and tells what changed since the last time.
func (s *server) reconcile(ctx context.Context, ref string) (controller.Result, error) {
	x, complete := s.index.Load(ctx)
	if !complete || x.stores[ref] == nil {
		return controller.Result{}, nil // sync queues it again when it is there
	}
	st := x.stores[ref]
	h := s.backends.storeOf(ctx, st)
	if ctx.Err() != nil {
		return controller.Result{}, ctx.Err()
	}
	cond := catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "Ready", Message: h.Message}
	switch h.State {
	case isNotReady:
		cond.Status, cond.Reason = "False", "NotReady"
		if h.reason != "" {
			cond.Reason = strings.ToUpper(h.reason[:1]) + h.reason[1:]
		}
	case unavailable:
		cond.Status, cond.Reason = "Unknown", "Unavailable"
	}
	s.status.Report(ref, cond)
	c := counted{st.Connection, h.State, map[string]int{}}
	defer func() {
		s.watched.mu.Lock()
		defer s.watched.mu.Unlock()
		if s.watched.of[ref] != "" {
			s.watched.counts[ref] = c
		}
	}()
	soon := controller.Result{RequeueAfter: recheckSoon}
	if h.State != ready {
		return soon, nil
	}
	names := s.named(x, ref)
	got, err := s.backends.lookup(ctx, st, names, 0)
	if ctx.Err() != nil {
		return controller.Result{}, ctx.Err()
	}
	if got == nil && len(names) > 0 {
		return soon, nil // not ready after all: the next look says why
	}
	before, now := s.seen.get(ref), map[string]string{}
	var changed []string // keys
	tell := map[string][]secretView{}
	for i, a := range got {
		v, id := s.view(a), names[i].Key+"\x00"+names[i].Property
		cur, old := conditionOf(v), before[id]
		c.secrets[v.State]++
		if a.stale || v.State == secretstore.Unavailable {
			if old != "" {
				now[id] = old
			}
			continue
		}
		now[id] = cur
		if cur == old || old == "" && topicOf(cur) == "" {
			continue
		}
		changed = append(changed, names[i].Key)
		if t := topicOf(cur); t != "" {
			tell[t] = append(tell[t], v)
		}
	}
	told := map[string]bool{} // each page once
	for _, e := range x.uses[ref] {
		if slices.ContainsFunc(e.Refs, func(r named) bool { return r.Store == ref && slices.Contains(changed, r.Key) }) {
			// The page of what it is an instance of shows its secrets too.
			for _, page := range []string{e.Ref, e.InstanceOf} {
				if page != "" && !told[page] {
					told[page] = true
					s.events.PublishContext(ctx, events.Event{Type: secretChanged, Subject: page, To: owners(e.Owner, st.Owner)})
				}
			}
		}
	}
	for _, t := range []string{topicMissing, topicExpiring} {
		if err := s.tell(ctx, x, st, t, tell[t]); err != nil {
			return controller.Result{}, err // told again later, so not kept yet
		}
	}
	if len(changed) > 0 || len(before) != len(now) {
		if err := s.seen.set(ref, now); err != nil {
			return controller.Result{}, fmt.Errorf("keep what owners were told: %w", err)
		}
	}
	if err != nil {
		return soon, nil
	}
	every := s.cfg.Load().checkInterval
	return controller.Result{RequeueAfter: every - every/10 + rand.N(every/5)}, nil
}

func owners(refs ...string) []string {
	slices.Sort(refs)
	return slices.DeleteFunc(slices.Compact(refs), func(r string) bool { return r == "" })
}

// tell sends the store's owner one notification for all of vs. Only the
// owner: those the store is shared with use it without seeing into it.
func (s *server) tell(ctx context.Context, x *index, st *store, topic string, vs []secretView) error {
	if len(vs) == 0 || st.Owner == "" {
		return nil
	}
	_, name, _ := strings.Cut(st.Ref, "/")
	if st.Title != "" {
		name = st.Title
	}
	title := strconv.Itoa(len(vs)) + " secrets in " + name + " need attention"
	if len(vs) == 1 {
		title = "A secret in " + name + " needs attention"
	}
	var b strings.Builder
	stamps := map[string]time.Time{}
	for i, v := range vs {
		if i == maxTold {
			fmt.Fprintf(&b, "\nAnd %d more.", len(vs)-i)
			break
		}
		line := v.Message
		if v.Warning == expiring {
			at := "expires" + strconv.Itoa(i)
			stamps[at] = *v.ExpiresAt
			line = "It expires on {" + at + "|date}. Write a new version in the store."
		}
		fmt.Fprintf(&b, "%s: %s Used by %s.\n", cut(v.Key, 120), line, count(len(x.users(st.Ref, v.Key))))
	}
	msg := map[string]any{"to": []string{st.Owner}, "topic": topic, "title": cut(title, 120), "body": cut(strings.TrimSpace(b.String()), 2000),
		"severity": "warning", "dedupeKey": cut(topic+" "+st.Ref+" "+vs[0].Key, 200), "labels": map[string]string{"entity": cut(st.Ref, 200)}}
	if len(stamps) > 0 {
		msg["timestamps"] = stamps
	}
	if link := s.pageOf(ctx, st.Ref); link != "" {
		msg["link"] = link
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path("notify.v1", "", "/notifications"), Body: msg}, nil)
	result := "sent"
	defer func() { s.metrics.told.WithLabelValues(topic, result).Inc() }()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, core.ErrNotInstalled):
		result = "not_installed"
		return nil
	case errors.Is(err, core.ErrUnavailable):
		result = "failed"
		return fmt.Errorf("send a notification: %w", err)
	}
	result = "refused"
	slog.WarnContext(ctx, "a notification was refused", "store", st.Ref, "topic", topic, "err", err)
	return nil
}

func count(n int) string {
	if n == 1 {
		return "1 entity"
	}
	return strconv.Itoa(n) + " entities"
}

// pageOf is the entity's page in the catalog, "" when it is not known.
func (s *server) pageOf(ctx context.Context, ref string) string {
	ps, err := s.calls().Providers(ctx, "catalog.v1", "")
	if err != nil || len(ps) == 0 || !strings.HasPrefix(ps[0].Mount, "/") {
		return ""
	}
	return strings.TrimRight(ps[0].Mount, "/") + "/" + strings.Replace(ref, ":", "/", 1)
}

// cut shortens s to n characters.
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
