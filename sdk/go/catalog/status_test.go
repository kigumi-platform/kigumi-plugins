package catalog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type statusCall struct {
	method, path string
	conds        []Condition
}

// statusCore answers status calls with the codes in answers, then 204.
func statusCore(t *testing.T, answers ...int) (*httptest.Server, func() []statusCall) {
	var mu sync.Mutex
	var calls []statusCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("token %q", r.Header.Get("Authorization"))
		}
		var in struct{ Conditions []Condition }
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &in)
		mu.Lock()
		calls = append(calls, statusCall{r.Method, r.URL.EscapedPath(), in.Conditions})
		code := 204
		if len(answers) > 0 {
			code, answers = answers[0], answers[1:]
		}
		mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []statusCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]statusCall(nil), calls...)
	}
}

func waitCalls(t *testing.T, calls func() []statusCall, n int) []statusCall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(calls()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d calls, want %d: %+v", len(calls()), n, calls())
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // and no more
	return calls()
}

func TestStatusReporter(t *testing.T) {
	srv, calls := statusCore(t, 503)
	r := NewStatusReporter(srv.URL+"/", "tok", WithStatusResend(0))
	ok := Condition{Type: "Delivering", Status: "True", Reason: "Delivered"}
	bad := Condition{Type: "Delivering", Status: "False", Reason: "Rejected", Message: "The endpoint answered 500"}
	// Before Run: only the latest of each ref is sent.
	r.Report("outgoingwebhook.notify.kigumi:team-a/ops hook", ok)
	r.Report("outgoingwebhook.notify.kigumi:team-a/ops hook", bad)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	// 503 first, then sent again.
	got := waitCalls(t, calls, 2)
	if got[1].method != "PUT" || got[1].path != "/_kigumi/cap/entity-status.v1/entities/outgoingwebhook.notify.kigumi/team-a/ops%20hook" ||
		len(got[1].conds) != 1 || got[1].conds[0] != bad {
		t.Fatalf("%+v", got)
	}
	// What the catalog has is not sent again; a change is; a clear deletes.
	r.Report("outgoingwebhook.notify.kigumi:team-a/ops hook", bad)
	r.Report("outgoingwebhook.notify.kigumi:team-a/ops hook", ok)
	got = waitCalls(t, calls, 3)
	if len(got) != 3 || got[2].conds[0] != ok {
		t.Fatalf("%+v", got)
	}
	r.Clear("outgoingwebhook.notify.kigumi:team-a/ops hook")
	r.Clear("outgoingwebhook.notify.kigumi:team-a/never")
	got = waitCalls(t, calls, 4)
	if len(got) != 4 || got[3].method != "DELETE" {
		t.Fatalf("%+v", got)
	}
	// After a resend, everything the catalog should have goes again.
	r.Report("component:default/a", ok)
	waitCalls(t, calls, 5)
	r.ResendAll()
	if got = waitCalls(t, calls, 6); len(got) != 6 || got[5].path != "/_kigumi/cap/entity-status.v1/entities/component/default/a" {
		t.Fatalf("%+v", got)
	}
}

// A refusal is dropped, not retried; a 404 entity is not retried either.
func TestStatusReporterRefused(t *testing.T) {
	srv, calls := statusCore(t, 400, 404)
	r := NewStatusReporter(srv.URL, "tok", WithStatusResend(0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	r.Report("component:default/a", Condition{Type: "Ready", Status: "Yes"})
	waitCalls(t, calls, 1)
	r.Report("component:default/gone", Condition{Type: "Ready", Status: "True"})
	waitCalls(t, calls, 2)
	time.Sleep(700 * time.Millisecond) // longer than the first retry's wait
	if got := calls(); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	// Not a full ref: nothing is sent.
	r.Report("a", Condition{Type: "Ready", Status: "True"})
	if got := waitCalls(t, calls, 2); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestNilStatusReporter(t *testing.T) {
	var r *StatusReporter
	r.Report("component:default/a", Condition{Type: "Ready", Status: "True"})
	r.Clear("component:default/a")
	r.ResendAll()
}

// Conditions of other types stay: each report sends them all.
func TestStatusReporterMerges(t *testing.T) {
	srv, calls := statusCore(t)
	r := NewStatusReporter(srv.URL, "tok", WithStatusResend(0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	ready := Condition{Type: "Ready", Status: "True"}
	r.Report("component:default/a", ready)
	waitCalls(t, calls, 1)
	r.Report("component:default/a", Condition{Type: "Delivering", Status: "False"})
	got := waitCalls(t, calls, 2)
	if c := got[1].conds; len(c) != 2 || c[0] != ready || c[1].Type != "Delivering" {
		t.Fatalf("%+v", got[1])
	}
	r.Remove("component:default/a", "Delivering")
	got = waitCalls(t, calls, 3)
	if c := got[2].conds; got[2].method != "PUT" || len(c) != 1 || c[0] != ready {
		t.Fatalf("%+v", got[2])
	}
	r.Remove("component:default/a", "Ready")
	if got = waitCalls(t, calls, 4); got[3].method != "DELETE" {
		t.Fatalf("%+v", got[3])
	}
	r.Remove("component:default/a", "Ready") // nothing left: nothing sent
	if got = waitCalls(t, calls, 4); len(got) != 4 {
		t.Fatalf("%+v", got)
	}
}

// A change back to what the catalog had, made while another is sent, is
// sent after it: the catalog ends with the latest.
func TestStatusReporterChangeBackInFlight(t *testing.T) {
	var mu sync.Mutex
	var last []Condition
	arrived, release := make(chan struct{}, 4), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Conditions []Condition }
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		last = in.Conditions
		mu.Unlock()
		arrived <- struct{}{}
		if in.Conditions[0].Reason == "B" {
			<-release // hold B in flight
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(srv.Close)
	r := NewStatusReporter(srv.URL, "tok", WithStatusResend(0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	a := Condition{Type: "Ready", Status: "True", Reason: "A"}
	b := Condition{Type: "Ready", Status: "False", Reason: "B"}
	r.Report("component:default/x", a)
	<-arrived
	r.Report("component:default/x", b)
	<-arrived
	r.Report("component:default/x", a) // back to what the catalog had, while B is sent
	close(release)
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("A was not sent again")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(last) != 1 || last[0] != a {
		t.Errorf("catalog has %+v, want A", last)
	}
}

// After Reset, as when another replica reports from now on, nothing is sent
// again, nor cleared.
func TestStatusReset(t *testing.T) {
	srv, calls := statusCore(t)
	r := NewStatusReporter(srv.URL, "tok", WithStatusResend(20*time.Millisecond))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go r.Run(ctx)
	r.Report("webhook:default/a", Condition{Type: ConditionReady, Status: "True"})
	waitCalls(t, calls, 2)
	r.Reset()
	r.requeue("webhook:default/a") // one that was being tried again
	time.Sleep(30 * time.Millisecond)
	n := len(calls())
	time.Sleep(100 * time.Millisecond)
	for _, c := range calls() {
		if c.method != http.MethodPut {
			t.Errorf("%s %s", c.method, c.path)
		}
	}
	if m := len(calls()); m != n {
		t.Errorf("sent %d more", m-n)
	}
}
