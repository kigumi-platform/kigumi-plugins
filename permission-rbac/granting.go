package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// What a declared permission implies (its implies, as core lists it) is
// granted with it: a role with notifications.admin.silences.manage may
// read silences too, whatever the plugin checks. The plugin reads core's
// list at start and every declaredEvery, and keeps the last it read while
// core does not answer; before the first, nothing implies anything, which
// grants less, never more.

const declaredEvery = 30 * time.Second

// granting maps a permission to the others that grant it: those that imply
// it, directly or through others.
type granting map[string][]string

func grantingOf(decl []Declared) granting {
	implies := map[string][]string{}
	for _, d := range decl {
		implies[d.Name] = d.Implies
	}
	out := granting{}
	for held := range implies {
		seen := map[string]bool{held: true}
		queue := slices.Clone(implies[held])
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			if seen[p] {
				continue
			}
			seen[p] = true
			out[p] = append(out[p], held)
			queue = append(queue, implies[p]...)
		}
	}
	for p := range out {
		slices.Sort(out[p])
	}
	return out
}

// grantedBy is the permissions that grant permission besides itself.
func (s *server) grantedBy(permission string) []string {
	if g := s.granting.Load(); g != nil {
		return (*g)[permission]
	}
	return nil
}

// watchDeclared reads core's list now and every declaredEvery until ctx
// ends.
func (s *server) watchDeclared(ctx context.Context) {
	tick, stop := s.newTicker(declaredEvery)
	defer stop()
	for {
		s.refreshDeclared(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
	}
}

// refreshDeclared reads core's list and keeps what it implies.
func (s *server) refreshDeclared(ctx context.Context) {
	decl, err := s.declared(ctx)
	if err != nil {
		slog.DebugContext(ctx, "cannot read the declared permissions; keeping the last", "err", err)
		return
	}
	g := grantingOf(decl)
	s.granting.Store(&g)
}

// undeclaredMessage says names grant nothing.
func undeclaredMessage(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	what := "is"
	if len(names) > 1 {
		what = "are"
	}
	return strings.Join(quoted, ", ") + " " + what + " not declared by core, a contract or a plugin, so " + map[bool]string{true: "it grants", false: "they grant"}[len(names) == 1] +
		" nothing: a typo, or a plugin that is not running"
}
