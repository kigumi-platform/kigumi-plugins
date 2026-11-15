package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// fakeCore lists n entities of kind "thing" a page at a time, the second
// page incomplete when partial; other kinds answer status with code.
func fakeCore(t *testing.T, n int, partial bool, status int, code string) (*Client, *[]string) {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != listPath {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		asked = append(asked, r.Header.Get("X-Kigumi-Identity")+" "+r.URL.Query().Get("namespace"))
		if r.URL.Query().Get("kind") != "thing" {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": "x"}})
			return
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		items := []map[string]int{}
		for i := offset; i < min(offset+2, n); i++ {
			items = append(items, map[string]int{"i": i})
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items, "total": n, "complete": !(partial && offset == 2)})
	}))
	t.Cleanup(srv.Close)
	return &Client{Core: srv.URL, Token: "tok"}, &asked
}

func TestListPagesAndComplete(t *testing.T) {
	for _, partial := range []bool{false, true} {
		c, asked := fakeCore(t, 5, partial, 0, "")
		var got []string
		complete, err := c.List(t.Context(), Query{Kind: "thing", Namespace: "ops"}, "id-token", func(b json.RawMessage) { got = append(got, string(b)) })
		if err != nil || len(got) != 5 || complete == partial {
			t.Errorf("partial %v: complete %v, %v, %v", partial, complete, err, got)
		}
		if len(*asked) != 3 || (*asked)[0] != "id-token ops" {
			t.Errorf("asked %v: three pages as the person, in the namespace", *asked)
		}
	}
}

func TestListWithoutKindOrCatalog(t *testing.T) {
	for _, tt := range []struct {
		status   int
		code     string
		complete bool
		err      bool
	}{
		{http.StatusBadRequest, "bad_filter", true, false},
		{http.StatusNotFound, "capability_not_found", false, true},
		{http.StatusServiceUnavailable, "provider_unavailable", false, true},
		{http.StatusNotFound, "not_found", false, true},
	} {
		c, _ := fakeCore(t, 0, false, tt.status, tt.code)
		complete, err := c.List(t.Context(), Query{Kind: "other"}, "", func(json.RawMessage) { t.Error("an entity") })
		var e *Error
		switch {
		case tt.code == "capability_not_found":
			if complete || !errors.Is(err, ErrNoCatalog) {
				t.Errorf("no catalog: complete %v, %v", complete, err)
			}
		case complete != tt.complete || (err != nil) != tt.err || (tt.err && (!errors.As(err, &e) || e.Status != tt.status || e.Code != tt.code)):
			t.Errorf("%d %s: complete %v, %v", tt.status, tt.code, complete, err)
		}
	}
	if _, err := (&Client{}).List(t.Context(), Query{Kind: "thing"}, "", nil); err == nil {
		t.Error("no core: no error")
	}
}

// answer is what a fake Fetch answers next.
type answer struct {
	val      string
	complete bool
	err      error
}

func TestCache(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var next answer
	fetches := 0
	c := &Cache[string]{What: "things", TTL: time.Minute, Now: func() time.Time { return now },
		Fetch: func(context.Context) (string, bool, error) { fetches++; return next.val, next.complete, next.err }}
	load := func(want string, wantComplete bool, wantFetches int) {
		t.Helper()
		if v, complete := c.Load(t.Context()); v != want || complete != wantComplete || fetches != wantFetches {
			t.Fatalf("got %q %v after %d fetches, want %q %v after %d", v, complete, fetches, want, wantComplete, wantFetches)
		}
	}
	// Before any complete answer, an incomplete one is the best known,
	// and is asked again after DefaultRetry.
	next = answer{"part", false, nil}
	load("part", false, 1)
	now = now.Add(DefaultRetry - time.Second)
	load("part", false, 1)
	now = now.Add(time.Second)
	next = answer{"", false, errors.New("down")}
	load("part", false, 2) // a failure keeps it
	now = now.Add(DefaultRetry)
	next = answer{"all", true, nil}
	load("all", true, 3)
	// A complete answer is used for TTL, and an incomplete one never
	// replaces it; nor does a failure.
	now = now.Add(time.Minute - time.Second)
	load("all", true, 3)
	now = now.Add(time.Second)
	next = answer{"part", false, nil}
	load("all", true, 4)
	now = now.Add(DefaultRetry)
	next = answer{"", false, errors.New("down")}
	load("all", true, 5)
	now = now.Add(DefaultRetry)
	next = answer{"new", true, nil}
	load("new", true, 6)
	// Forget starts afresh; Retry says how soon to ask again.
	c.Forget()
	c.Retry = time.Second
	next = answer{"", false, errors.New("down")}
	load("", false, 7)
	now = now.Add(time.Second)
	next = answer{"x", false, nil}
	load("x", false, 8)
}
