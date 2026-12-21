package serviceaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAssume(t *testing.T) {
	var asks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		var in struct{ Sub, For string }
		json.NewDecoder(r.Body).Decode(&in)
		switch {
		case r.Header.Get("Authorization") != "Bearer tok" || in.For == "":
			w.WriteHeader(400)
		case in.Sub == "serviceaccount:default/private":
			w.WriteHeader(403)
		case in.Sub == "serviceaccount:default/gone":
			w.WriteHeader(404)
		default:
			fmt.Fprintf(w, `{"identity":"jwt-%s","expiresAt":%q,"account":{"sub":%q,"owner":"group:default/dev","groups":[]}}`,
				in.For, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339), in.Sub)
		}
	}))
	defer srv.Close()
	a := NewAssumer(srv.URL, "tok", nil)
	ctx := context.Background()
	tok, acct, err := a.Assume(ctx, "serviceaccount:default/ci", "workflow:default/build")
	if err != nil || tok != "jwt-workflow:default/build" || acct.Owner != "group:default/dev" {
		t.Fatalf("%q %+v %v", tok, acct, err)
	}
	// Kept for the same account and entity; asked again for another entity.
	a.Assume(ctx, "serviceaccount:default/ci", "workflow:default/build")
	if asks.Load() != 1 {
		t.Errorf("asked %d times", asks.Load())
	}
	if tok, _, _ := a.Assume(ctx, "serviceaccount:default/ci", "workflow:default/deploy"); tok != "jwt-workflow:default/deploy" || asks.Load() != 2 {
		t.Errorf("%q, asked %d", tok, asks.Load())
	}
	// Near its end, asked again.
	a.now = func() time.Time { return time.Now().Add(4*time.Minute + 30*time.Second) }
	a.Assume(ctx, "serviceaccount:default/ci", "workflow:default/build")
	if asks.Load() != 3 {
		t.Errorf("not renewed: %d", asks.Load())
	}
	if _, _, err := a.Assume(ctx, "serviceaccount:default/private", "workflow:default/build"); !errors.Is(err, ErrNotAssumable) {
		t.Errorf("private: %v", err)
	}
	if _, _, err := a.Assume(ctx, "serviceaccount:default/gone", "workflow:default/build"); !errors.Is(err, ErrNoAccount) {
		t.Errorf("gone: %v", err)
	}
	srv.Close()
	if _, _, err := a.Assume(ctx, "serviceaccount:default/x", "workflow:default/build"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("down: %v", err)
	}
}
