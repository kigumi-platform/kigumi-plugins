package health

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestConditions(t *testing.T) {
	now := time.Unix(1000, 0)
	c := &Conditions{now: func() time.Time { return now }}
	if code, a := c.Answer(); code != 200 || a.Status != "ok" || a.Conditions == nil {
		t.Fatalf("empty: %d %+v", code, a)
	}
	c.Set("Configured", true, "", "")
	c.Set("SourcesSynced", false, "WaitingForSources", "Waiting for 2 sources")
	code, a := c.Answer()
	if code != 503 || a.Status != "Waiting for 2 sources" || len(a.Conditions) != 2 || a.Conditions[0].Type != "Configured" {
		t.Fatalf("not ready: %d %+v", code, a)
	}
	first := a.Conditions[1].LastTransitionTime

	// The same status again keeps its transition time; another moves it.
	now = now.Add(time.Minute)
	c.Set("SourcesSynced", false, "WaitingForSources", "Waiting for 1 source")
	if x, _ := c.Get("SourcesSynced"); !x.LastTransitionTime.Equal(first) || x.Message != "Waiting for 1 source" {
		t.Errorf("same status moved: %+v", x)
	}
	now = now.Add(time.Minute)
	c.Set("SourcesSynced", true, "Listed", "")
	if x, _ := c.Get("SourcesSynced"); !x.LastTransitionTime.Equal(now.UTC()) || x.Status != True || x.Reason != "Listed" {
		t.Errorf("transition: %+v", x)
	}

	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/health", nil))
	var body Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 || body.Status != "ok" || len(body.Conditions) != 2 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}

	c.SetStatus("Indexed", Unknown, "", "")
	if !c.Ready() {
		t.Error("Unknown gates traffic")
	}
	c.Set("Optional", false, "", "")
	if code, a := c.Answer(); code != 503 || a.Status != "Optional is False" {
		t.Errorf("unnamed False: %d %+v", code, a)
	}
	c.SetReady(func(l []Condition) bool {
		x, _ := find(l, "SourcesSynced")
		return x.Status == True
	})
	if !c.Ready() {
		t.Error("SetReady ignored")
	}
	c.ReadyWhen("SourcesSynced", "Indexed")
	if c.Ready() {
		t.Error("ReadyWhen took Unknown as True")
	}
	c.ReadyWhen("SourcesSynced", "Absent")
	if c.Ready() {
		t.Error("ReadyWhen took an unset condition as True")
	}
	c.ReadyWhen("SourcesSynced")
	if !c.Ready() {
		t.Error("ReadyWhen: a False condition outside it gates traffic")
	}
	c.Remove("Optional")
	if _, ok := c.Get("Optional"); ok || len(c.List()) != 3 {
		t.Error("Remove")
	}
}

func find(l []Condition, typ string) (Condition, bool) {
	for _, x := range l {
		if x.Type == typ {
			return x, true
		}
	}
	return Condition{}, false
}

func TestConditionsRefuse(t *testing.T) {
	for name, f := range map[string]func(c *Conditions){
		"lower type": func(c *Conditions) { c.Set("synced", true, "", "") },
		"bad reason": func(c *Conditions) { c.Set("Synced", true, "not camel", "") },
		"bad status": func(c *Conditions) { c.SetStatus("Synced", "Maybe", "", "") },
		"too many": func(c *Conditions) {
			for i := range MaxConditions + 1 {
				c.Set("C"+string(rune('a'+i)), true, "", "")
			}
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f(&Conditions{})
		}()
	}
}

// SetConfigured and SetResult set conditions the same way in every plugin.
func TestStandardConditions(t *testing.T) {
	var c Conditions
	c.SetConfigured(false)
	if code, a := c.Answer(); code != http.StatusServiceUnavailable || a.Status != "Waiting for its config from core" || a.Conditions[0].Reason != "WaitingForConfig" {
		t.Errorf("unconfigured: %d %+v", code, a)
	}
	c.SetConfigured(true)
	c.ReadyWhen(Configured)
	c.SetResult("SourceSynced", errors.New("dial tcp: refused"), "Fetched", "FetchFailed")
	code, a := c.Answer()
	if code != http.StatusOK || len(a.Conditions) != 2 || a.Conditions[1].Status != False || a.Conditions[1].Reason != "FetchFailed" || a.Conditions[1].Message != "dial tcp: refused" {
		t.Errorf("failed fetch, not gating: %d %+v", code, a)
	}
	c.SetResult("SourceSynced", nil, "Fetched", "FetchFailed")
	if x, _ := c.Get("SourceSynced"); x.Status != True || x.Reason != "Fetched" || x.Message != "" {
		t.Errorf("fetched: %+v", x)
	}
}

// A source is ready once configured and its first fetch ended, however it
// went; while it goes on, the answer says so.
func TestReadyWhenTried(t *testing.T) {
	var c Conditions
	c.ReadyWhenTried("SourceSynced")
	c.SetConfigured(true)
	c.SetStatus("SourceSynced", Unknown, "Cloning", "Cloning the repository for the first time")
	if code, a := c.Answer(); code != http.StatusServiceUnavailable || a.Status != "Cloning the repository for the first time" {
		t.Errorf("first fetch: %d %+v", code, a)
	}
	c.SetResult("SourceSynced", errors.New("not found"), "Fetched", "FetchFailed")
	if code, _ := c.Answer(); code != http.StatusOK {
		t.Errorf("tried and failed: %d, want ready with its problems", code)
	}
	c.SetConfigured(false)
	if code, _ := c.Answer(); code != http.StatusServiceUnavailable {
		t.Errorf("unconfigured: %d", code)
	}
}

// A severity is the type's: kept as its status changes, in the answer,
// and an Info condition False keeps the plugin ready.
func TestSeverity(t *testing.T) {
	var c Conditions
	c.SetStatus("MailReachable", False, "Refused", "the mail server refused")
	c.SetSeverity("MailReachable", SeverityInfo)
	if got, _ := c.Get("MailReachable"); got.Severity != SeverityInfo {
		t.Errorf("set on one already there: %+v", got)
	}
	if !c.Ready() {
		t.Error("not ready for an Info condition False")
	}
	c.SetStatus("MailReachable", True, "Reached", "")
	c.SetStatus("MailReachable", False, "Refused", "")
	if got, _ := c.Get("MailReachable"); got.Severity != SeverityInfo {
		t.Errorf("lost as the status changed: %+v", got)
	}
	c.SetSeverity("Synced", SeverityWarning)
	c.Set("Synced", false, "Failed", "")
	if code, a := c.Answer(); code != 503 || a.Conditions[1].Severity != SeverityWarning {
		t.Errorf("%d %+v", code, a)
	}
	c.SetSeverity("Synced", SeverityError)
	if got, _ := c.Get("Synced"); got.Severity != "" {
		t.Errorf("Error is the default, left out: %+v", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("no panic on an unknown severity")
		}
	}()
	c.SetSeverity("Synced", "Critical")
}

// TestReplica: the answer tells this process from others, and whether its
// records are its own.
func TestReplica(t *testing.T) {
	var c Conditions
	_, a := c.Answer()
	_, b := c.Answer()
	if a.Replica.ID == "" || a.Replica.ID != b.Replica.ID || a.Replica.Started.IsZero() || a.Replica.OwnRecords {
		t.Errorf("replica %+v, then %+v", a.Replica, b.Replica)
	}
	c.SetOwnRecords(true)
	if _, a = c.Answer(); !a.Replica.OwnRecords {
		t.Error("ownRecords is not told")
	}
}
