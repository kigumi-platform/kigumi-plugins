package observed

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// TestObserved has one replica see a condition change, and another report it.
func TestObserved(t *testing.T) {
	was := every
	every = 20 * time.Millisecond
	defer func() { every = was }()
	storetest.Run(t, Migrations, func(t *testing.T, e *storetest.Env) {
		ctx := t.Context()
		db := e.Open(t)
		const ref = "OutgoingWebhook:default/ops"
		Report(ctx, db, nil, ref, catalog.Condition{}) // without core: nothing

		sent := make(chan string, 100)
		core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			sent <- string(b)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer core.Close()
		ended, end := context.WithCancel(ctx)
		end()
		Report(ended, db, catalog.NewStatusReporter(core.URL, "t"), ref, catalog.Condition{Type: "Delivering", Status: "False", Reason: "Rejected"})

		run, stop := context.WithCancel(ctx)
		var loops sync.WaitGroup
		defer loops.Wait()
		defer stop()
		other := catalog.NewStatusReporter(core.URL, "t")
		loops.Go(func() { other.Run(run) })
		loops.Go(func() { Run(run, db, other) })
		select {
		case b := <-sent:
			if !strings.Contains(b, "Rejected") {
				t.Errorf("reports %s", b)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the other replica reports nothing")
		}

		kept := func(want int) {
			t.Helper()
			var n int
			if err := db.Row(ctx, `SELECT count(*) FROM observed`, nil, &n); err != nil || n != want {
				t.Errorf("%d kept, want %d: %v", n, want, err)
			}
		}
		Only(ctx, db, "Webhook", nil) // another kind
		kept(1)
		Only(ctx, db, "OutgoingWebhook", map[string]bool{ref: true})
		kept(1)
		Only(ctx, db, "OutgoingWebhook", nil)
		kept(0)
	})
}
