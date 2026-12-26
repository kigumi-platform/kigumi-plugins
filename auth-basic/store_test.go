package main

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

func TestNormalizeUsername(t *testing.T) {
	got, err := normalizeUsername("Alice.B@Example-1")
	if err != nil || got != "alice.b@example-1" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{"", "has space", "slash/x", strings.Repeat("a", 65), "ü"} {
		if _, err := normalizeUsername(bad); err == nil {
			t.Errorf("username %q accepted", bad)
		}
	}
	if _, err := normalizeUsername(strings.Repeat("a", 64)); err != nil {
		t.Errorf("64 chars rejected: %v", err)
	}
}

func TestParseGroups(t *testing.T) {
	got, err := parseGroups("dev, ops,dev")
	if err != nil || len(got) != 2 || got[0] != "dev" || got[1] != "ops" {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := parseGroups(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v, %v", got, err)
	}
	for _, bad := range []string{"UPPER", "a b", "a/b", strings.Repeat("g", 65)} {
		if _, err := parseGroups(bad); err == nil {
			t.Errorf("group %q accepted", bad)
		}
	}
}

func TestStore(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx := t.Context()
		s := &store{e.Open(t)}
		at := time.Unix(1700000000, 0).UTC()
		if n, err := s.count(ctx); err != nil || n != 0 {
			t.Errorf("empty: %d %v", n, err)
		}
		for _, n := range []string{"bob", "alice"} {
			if err := s.add(ctx, User{Username: n, PasswordHash: "h-" + n, Groups: []string{"dev"}, CreatedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.add(ctx, User{Username: "bob"}); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Errorf("twice: %v", err)
		}
		if us, err := s.list(ctx); err != nil || len(us) != 2 || us[0].Username != "alice" || us[0].PasswordHash != "h-alice" || us[0].Groups[0] != "dev" || !us[0].CreatedAt.Equal(at) {
			t.Errorf("%+v %v", us, err)
		}
		if err := s.setGroups(ctx, "alice", nil); err != nil {
			t.Fatal(err)
		}
		if err := s.setPassword(ctx, "alice", "new"); err != nil {
			t.Fatal(err)
		}
		if u, ok, err := s.lookup(ctx, "Alice"); err != nil || !ok || len(u.Groups) != 0 || u.PasswordHash != "new" {
			t.Errorf("%+v %v %v", u, ok, err)
		}
		if err := s.remove(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
		for what, err := range map[string]error{"groups": s.setGroups(ctx, "alice", nil), "password": s.setPassword(ctx, "alice", "x"), "remove": s.remove(ctx, "alice")} {
			if err == nil || !strings.Contains(err.Error(), "not found") {
				t.Errorf("%s of nobody: %v", what, err)
			}
		}
		if _, ok, err := s.lookup(ctx, "alice\x00"); ok || err != nil {
			t.Errorf("odd name: %v %v", ok, err)
		}

		// Replicas that start at once share one key.
		keys := make([]string, 5)
		var wg sync.WaitGroup
		for i := range keys {
			wg.Go(func() {
				k, err := s.sessionKey(ctx)
				if err != nil || len(k) != keyLen {
					t.Errorf("key: %d %v", len(k), err)
				}
				keys[i] = string(k)
			})
		}
		wg.Wait()
		if len(slices.Compact(keys)) != 1 {
			t.Error("more than one key")
		}
		if err := s.signOut(ctx); err != nil {
			t.Fatal(err)
		}
		if k, err := s.sessionKey(ctx); err != nil || string(k) == keys[0] {
			t.Errorf("the key stayed: %v", err)
		}
	})
}
