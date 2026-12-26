package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

var gateNow = time.Date(2026, 11, 23, 1, 0, 0, 0, time.UTC)

// gateWorld is a world whose core also answers what the gate asks: the
// Workflow, with spec.suspend when set; permission.v1, deciding by rules;
// the engine's runs; and entity-status.v1, keeping the Admitted condition.
type gateWorld struct {
	*world
	suspend string            // new-service's spec.suspend, JSON; "" none
	runs    map[string]string // the engine's runs by id, JSON
	// secrets is what secrets.v1 answers of the Workflow's one secret, JSON;
	// "" for a Workflow without.
	secrets string
	// rules answer workflows.gate.use and workflow.run.start: allowed, and
	// the rule; a permission not there is default-deny.
	rules map[string][2]string
	// checks are the checks permission.v1 was asked, as "permission
	// context-JSON".
	checks   []string
	mu       sync.Mutex
	admitted []catalog.Condition
}

func newGateWorld(t *testing.T) *gateWorld {
	gw := &gateWorld{world: newWorld(t), runs: map[string]string{},
		rules: map[string][2]string{"workflows.gate.use": {"true", "rolebinding/bots"}, permRunStart: {"true", "rolebinding/bots"}}}
	gw.s.now = func() time.Time { return gateNow }
	gw.hook = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/workflow/default/new-service":
			e := workflowEntity
			if gw.suspend != "" {
				e = strings.Replace(e, `"engine":`, `"suspend": `+gw.suspend+`, "engine":`, 1)
			}
			if gw.secrets != "" {
				e = strings.Replace(e, `"engine":`, `"secrets": {"git": {"store": "secretstore:default/a", "key": "github"}}, "engine":`, 1)
			}
			w.Write([]byte(e))
		case r.URL.Path == "/_kigumi/cap/secrets.v1/locations":
			if r.Header.Get("X-Kigumi-Identity") != "" || r.URL.Query().Get("entity") != "workflow:default/new-service" {
				t.Errorf("secrets asked for %s", r.URL.RawQuery)
			}
			if gw.secrets == "down" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			w.Write([]byte(gw.secrets))
		case r.URL.Path == "/_kigumi/cap/permission.v1/authorize":
			if gw.permDown {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			var in struct{ Checks []map[string]any }
			json.NewDecoder(r.Body).Decode(&in)
			out := []map[string]any{}
			for _, c := range in.Checks {
				if ref := c["resource"].(map[string]any)["ref"]; ref != "workflow:default/new-service" {
					t.Errorf("checked on %v", ref)
				}
				cx, _ := json.Marshal(c["context"])
				gw.checks = append(gw.checks, fmt.Sprint(c["permission"], " ", string(cx)))
				rule, ok := gw.rules[c["permission"].(string)]
				if !ok {
					rule = [2]string{"false", "default-deny"}
				}
				out = append(out, map[string]any{"allow": rule[0] == "true", "reason": rule[1]})
			}
			json.NewEncoder(w).Encode(map[string]any{"results": out})
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/workflow.v1@workflow-dagu/runs/"):
			if r.URL.Query().Get("entity") != "workflow:default/new-service" {
				t.Errorf("run read through %q", r.URL.Query().Get("entity"))
			}
			run, ok := gw.runs[strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/workflow.v1@workflow-dagu/runs/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error": {"code": "not_found", "message": "no such run"}}`))
				return true
			}
			w.Write([]byte(run))
		case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/entity-status.v1/entities/"):
			if r.URL.Path != "/_kigumi/cap/entity-status.v1/entities/workflow/default/new-service" {
				t.Errorf("status of %s", r.URL.Path)
			}
			var in struct{ Conditions []catalog.Condition }
			json.NewDecoder(r.Body).Decode(&in)
			gw.mu.Lock()
			gw.admitted = in.Conditions
			gw.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			return false
		}
		return true
	}
	return gw
}

// ask asks the gate with query q, answering the status and the answer.
func (gw *gateWorld) ask(t *testing.T, q url.Values) (int, map[string]any) {
	t.Helper()
	gw.checks = nil
	rec := gw.call("GET", apiPath+"/default/new-service/gate?"+q.Encode(), "", "")
	var ans map[string]any
	json.Unmarshal(rec.Body.Bytes(), &ans)
	return rec.Code, ans
}

// reporting has gw's server report the Admitted condition, and answers the
// last one reported once it is msg's.
func (gw *gateWorld) reporting(t *testing.T) func(prefix string) catalog.Condition {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	gw.s.status = catalog.NewStatusReporter(gw.s.core, testToken, catalog.WithStatusResend(0))
	go gw.s.status.Run(ctx)
	return func(prefix string) catalog.Condition {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			gw.mu.Lock()
			var c catalog.Condition
			if len(gw.admitted) == 1 {
				c = gw.admitted[0]
			}
			gw.mu.Unlock()
			if strings.HasPrefix(c.Message, prefix) || time.Now().After(deadline) {
				return c
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// TestGateSchedule: a run its schedule started goes on when the policy
// allows its account, and is skipped while the Workflow is suspended,
// without asking; the suspend ends at its until; another trigger is not
// suspended.
func TestGateSchedule(t *testing.T) {
	gw := newGateWorld(t)
	admitted := gw.reporting(t)
	q := url.Values{"trigger": {"schedule"}, "label": {"env=prod"}, "entity": {"component:default/receipts"}}
	code, ans := gw.ask(t, q)
	want := map[string]any{"allowed": true, "reason": "Allowed", "message": "Allowed by rolebinding/bots", "trigger": "schedule", "rule": "rolebinding/bots"}
	if code != 200 || !maps.Equal(ans, want) {
		t.Errorf("%d %v", code, ans)
	}
	// Entities by ref: the permission provider reads them in full.
	if !slices.Equal(gw.checks, []string{
		`workflows.gate.use null`,
		`workflow.run.start {"entities":[{"ref":"component:default/receipts"}],"labels":{"env":"prod"},"trigger":"schedule"}`,
	}) {
		t.Errorf("checks %q", gw.checks)
	}
	if c := admitted("A schedule run went on"); c.Status != "True" || c.Reason != "Allowed" || c.Type != "Admitted" || c.Severity != "Info" ||
		c.Message != "A schedule run went on at Nov 23, 2026, 01:00 UTC: Allowed by rolebinding/bots" {
		t.Errorf("admitted %+v", c)
	}

	gw.suspend = `{"enabled": true, "reason": "payments migration, INC-1234", "until": "2026-11-23T18:00:00+09:00"}`
	code, ans = gw.ask(t, url.Values{"trigger": {"schedule"}})
	want = map[string]any{"allowed": false, "reason": "Suspended", "trigger": "schedule", "until": "2026-11-23T18:00:00+09:00",
		"message": "Suspended in the Workflow until Nov 23, 2026, 09:00 UTC: payments migration, INC-1234"}
	if code != 200 || !maps.Equal(ans, want) || !slices.Equal(gw.checks, []string{"workflows.gate.use null"}) {
		t.Errorf("suspended: %d %v %q", code, ans, gw.checks)
	}
	if c := admitted("A schedule run was skipped"); c.Status != "False" || c.Reason != "Suspended" {
		t.Errorf("admitted %+v", c)
	}
	// Not a run its schedule started: suspend is not for it.
	if _, ans := gw.ask(t, url.Values{"trigger": {"api"}}); ans["reason"] != "Allowed" {
		t.Errorf("api: %v", ans)
	}
	// Without an end, and without a reason.
	gw.suspend = `{"enabled": true}`
	if _, ans := gw.ask(t, url.Values{"trigger": {"schedule"}}); ans["message"] != "Suspended in the Workflow" || ans["until"] != nil {
		t.Errorf("no end: %v", ans)
	}
	// Its until passed: the policy decides, and the answer says to remove it.
	gw.suspend = `{"enabled": true, "until": "2026-11-23T09:59:59+09:00"}`
	if _, ans := gw.ask(t, url.Values{"trigger": {"schedule"}}); ans["allowed"] != true ||
		ans["message"] != "Allowed by rolebinding/bots; its suspend ended at Nov 23, 2026, 00:59 UTC: remove spec.suspend" {
		t.Errorf("ended: %v", ans)
	}
	gw.suspend = `{"enabled": false, "reason": "kept as a note"}`
	if _, ans := gw.ask(t, url.Values{"trigger": {"schedule"}}); ans["message"] != "Allowed by rolebinding/bots" {
		t.Errorf("not enabled: %v", ans)
	}
}

// TestGateDenied: a run the policy denies its account is skipped, saying
// by which rule; one whose account may not ask is 403; permission.v1
// down is 503, which the CLI's --on-error decides on.
func TestGateDenied(t *testing.T) {
	gw := newGateWorld(t)
	gw.rules[permRunStart] = [2]string{"false", "policy/change-freeze#0"}
	code, ans := gw.ask(t, url.Values{"trigger": {"schedule"}})
	if code != 200 || ans["allowed"] != false || ans["reason"] != "Denied" || ans["rule"] != "policy/change-freeze#0" ||
		ans["message"] != "workflow.run.start is denied by policy/change-freeze#0" {
		t.Errorf("%d %v", code, ans)
	}
	delete(gw.rules, "workflows.gate.use")
	if code, ans := gw.ask(t, url.Values{"trigger": {"schedule"}}); code != 403 || len(gw.checks) != 1 {
		t.Errorf("may not ask: %d %v %q", code, ans, gw.checks)
	}
	gw.permDown = true
	if code, _ := gw.ask(t, url.Values{"trigger": {"schedule"}}); code != 503 {
		t.Errorf("permissions down: %d", code)
	}
	gw.metricsHave(t, `workflows_gate_answers_total{reason="Denied"} 1`, `workflows_gate_answers_total{reason="Allowed"} 0`,
		`workflows_gate_errors_total{cause="permission"} 1`, `workflows_gate_errors_total{cause="engine"} 0`)
}

// TestGateRun: with run, a run started in kigumi goes on without asking the
// policy; another is asked about with the engine's trigger and labels.
func TestGateRun(t *testing.T) {
	gw := newGateWorld(t)
	admitted := gw.reporting(t)
	gw.runs["create-service~r1"] = `{"id": "create-service~r1", "status": "running", "title": "x", "actions": [], "trigger": "manual", "startedBy": "user:default/alice", "labels": {"env": "prod"}}`
	gw.runs["create-service~s1"] = `{"id": "create-service~s1", "status": "running", "title": "x", "actions": [], "trigger": "schedule", "labels": {"env": "prod"}}`
	gw.runs["create-service~u1"] = `{"id": "create-service~u1", "status": "running", "title": "x", "actions": [], "trigger": "manual"}`
	gw.runs["create-service~w1"] = `{"id": "create-service~w1", "status": "running", "title": "x", "actions": []}`
	gw.suspend = `{"enabled": true, "reason": "migration"}`

	code, ans := gw.ask(t, url.Values{"run": {"create-service~r1"}})
	if code != 200 || ans["allowed"] != true || ans["reason"] != "StartedInKigumi" || ans["message"] != "Started in kigumi by user:default/alice, who was checked then" ||
		!slices.Equal(gw.checks, []string{"workflows.gate.use null"}) {
		t.Errorf("kigumi's: %d %v %q", code, ans, gw.checks)
	}
	if c := admitted("Run create-service~r1, by manual, went on"); c.Reason != "StartedInKigumi" || c.Status != "True" {
		t.Errorf("admitted %+v", c)
	}
	if code, ans := gw.ask(t, url.Values{"run": {"create-service~s1"}}); code != 200 || ans["reason"] != "Suspended" {
		t.Errorf("scheduled: %d %v", code, ans)
	}
	if c := admitted("Run create-service~s1, by schedule, was skipped at Nov 23, 2026, 01:00 UTC: Suspended in the Workflow: migration"); c.Reason != "Suspended" {
		t.Errorf("admitted %+v", c)
	}
	// Started in the engine, outside kigumi: asked about, as manual.
	if _, ans := gw.ask(t, url.Values{"run": {"create-service~u1"}}); ans["reason"] != "Allowed" ||
		!slices.Equal(gw.checks, []string{"workflows.gate.use null", `workflow.run.start {"labels":{},"trigger":"manual"}`}) {
		t.Errorf("outside: %v %q", ans, gw.checks)
	}
	// A trigger the engine does not say is other.
	gw.suspend = ""
	if _, ans := gw.ask(t, url.Values{"run": {"create-service~w1"}}); ans["trigger"] != "other" {
		t.Errorf("unknown trigger: %v", ans)
	}
	gw.suspend = `{"enabled": true}`
	gw.ask(t, url.Values{"run": {"create-service~s1"}})
	if c := admitted("Run create-service~s1, by schedule, was skipped"); c.Reason != "Suspended" || !strings.HasSuffix(c.Message, "Suspended in the Workflow") {
		t.Errorf("admitted %+v", c)
	}
	if code, _ := gw.ask(t, url.Values{"run": {"create-service~nope"}}); code != 404 {
		t.Errorf("no such run: %d", code)
	}
	gw.metricsHave(t, `workflows_gate_answers_total{reason="StartedInKigumi"} 1`, `workflows_gate_answers_total{reason="Suspended"} 2`,
		`workflows_gate_answers_total{reason="Allowed"} 2`, `workflows_gate_errors_total{cause="engine"} 0`)
}

// TestGateRequests: what the gate refuses to be asked.
func TestGateRequests(t *testing.T) {
	gw := newGateWorld(t)
	gw.entities = map[string]string{"component/default/secret": "403"}
	many := make([]string, 21)
	for i := range many {
		many[i] = "component:default/receipts"
	}
	for name, c := range map[string]struct {
		q    url.Values
		code int
	}{
		"neither":         {url.Values{}, 400},
		"both":            {url.Values{"run": {"a~b"}, "trigger": {"schedule"}}, 400},
		"bad trigger":     {url.Values{"trigger": {"cron"}}, 400},
		"bad run":         {url.Values{"run": {"a/b"}}, 400},
		"run and label":   {url.Values{"run": {"a~b"}, "label": {"a=b"}}, 400},
		"label":           {url.Values{"trigger": {"schedule"}, "label": {"novalue"}}, 400},
		"empty label key": {url.Values{"trigger": {"schedule"}, "label": {"=v"}}, 400},
		"long label":      {url.Values{"trigger": {"schedule"}, "label": {"a=" + strings.Repeat("x", 1000)}}, 400},
		"many entities":   {url.Values{"trigger": {"schedule"}, "entity": many}, 400},
		"unreadable":      {url.Values{"trigger": {"schedule"}, "entity": {"component:default/secret"}}, 422},
		"no entity":       {url.Values{"trigger": {"schedule"}, "entity": {"component:default/nope"}}, 422},
	} {
		if code, ans := gw.ask(t, c.q); code != c.code {
			t.Errorf("%s: %d %v", name, code, ans)
		}
	}
	gw.hook = nil // the Workflow is not there
	if code, _ := gw.call("GET", apiPath+"/default/gone/gate?trigger=schedule", "", ""), 0; code.Code != 404 {
		t.Errorf("no workflow: %d", code.Code)
	}
}

// TestSuspendedAt: when a suspend holds.
func TestSuspendedAt(t *testing.T) {
	for _, c := range []struct {
		suspend *suspend
		on      bool
		until   string
	}{
		{nil, false, ""},
		{&suspend{}, false, ""},
		{&suspend{Enabled: false, Until: "2026-11-24T00:00:00Z"}, false, ""},
		{&suspend{Enabled: true}, true, ""},
		{&suspend{Enabled: true, Until: "2026-11-24T00:00:00Z"}, true, "2026-11-24T00:00:00Z"},
		{&suspend{Enabled: true, Until: "2026-11-23T01:00:00Z"}, false, "2026-11-23T01:00:00Z"}, // at its until
		{&suspend{Enabled: true, Until: "next week"}, true, ""},
	} {
		var e entity
		e.Spec.Suspend = c.suspend
		on, until := e.suspendedAt(gateNow)
		got := ""
		if !until.IsZero() {
			got = until.Format(time.RFC3339)
		}
		if on != c.on || got != c.until {
			t.Errorf("%+v: %v %q", c.suspend, on, got)
		}
	}
}

// TestFormSuspend: the page shows the Workflow's spec.suspend and whether
// it holds now.
func TestFormSuspend(t *testing.T) {
	gw := newGateWorld(t)
	for spec, want := range map[string]string{
		"": "",
		`{"enabled": true, "reason": "migration", "until": "2026-11-24T00:00:00Z"}`: `{"active":true,"enabled":true,"reason":"migration","until":"2026-11-24T00:00:00Z"}`,
		`{"enabled": true, "until": "2026-11-22T00:00:00Z"}`:                        `{"active":false,"enabled":true,"until":"2026-11-22T00:00:00Z"}`,
		`{"enabled": false, "reason": "note"}`:                                      `{"active":false,"enabled":false,"reason":"note"}`,
	} {
		gw.suspend = spec
		rec := gw.call("GET", apiPath+"/default/new-service", "", "")
		var ans map[string]any
		json.Unmarshal(rec.Body.Bytes(), &ans)
		got := ""
		if ans["suspend"] != nil {
			b, _ := json.Marshal(ans["suspend"])
			got = string(b)
		}
		if rec.Code != 200 || got != want {
			t.Errorf("%s: %d %s", spec, rec.Code, got)
		}
	}
}

const gateLocations = `{"items": [{"field": "spec.secrets.git", "name": "git", "location": {"type": "vault", "path": "teams/a/github"}}]}`

// TestGateSecrets: a run that may go on is told where its secrets are when
// it asks, and doesn't go on when nobody can say or it can't use them.
func TestGateSecrets(t *testing.T) {
	gw := newGateWorld(t)
	admitted := gw.reporting(t)
	q := url.Values{"trigger": {"schedule"}, "secrets": {"true"}}
	if code, ans := gw.ask(t, q); code != 200 || ans["allowed"] != true || fmt.Sprint(ans["secrets"]) != "map[]" {
		t.Errorf("none: %d %v", code, ans)
	}
	gw.secrets = gateLocations
	if code, ans := gw.ask(t, q); code != 200 || fmt.Sprint(ans["secrets"]) != "map[git:map[path:teams/a/github type:vault]]" {
		t.Errorf("%d %v", code, ans)
	}
	if code, ans := gw.ask(t, url.Values{"trigger": {"schedule"}}); code != 200 || ans["secrets"] != nil {
		t.Errorf("not asked for: %d %v", code, ans)
	}
	gw.runs["create-service~r1"] = `{"id": "create-service~r1", "status": "running", "title": "x", "actions": [], "trigger": "manual", "startedBy": "user:default/alice"}`
	if code, ans := gw.ask(t, url.Values{"run": {"create-service~r1"}, "secrets": {"true"}}); code != 200 || ans["reason"] != "StartedInKigumi" || ans["secrets"] == nil {
		t.Errorf("started in kigumi: %d %v", code, ans)
	}
	gw.secrets = `{"items": [{"field": "spec.secrets.git", "name": "git", "reason": "The store isn't ready."}]}`
	if code, ans := gw.ask(t, q); code != 200 || ans["allowed"] != false || ans["reason"] != "SecretsUnusable" || ans["message"] != "secret git: The store isn't ready." || ans["secrets"] != nil {
		t.Errorf("unusable: %d %v", code, ans)
	}
	if c := admitted("A schedule run was skipped"); c.Status != "False" || c.Reason != "SecretsUnusable" {
		t.Errorf("%+v", c)
	}
	gw.secrets = "down"
	if code, ans := gw.ask(t, q); code != 503 || !strings.Contains(fmt.Sprint(ans), "secrets_unavailable") {
		t.Errorf("down: %d %v", code, ans)
	}
	// One that may not go on is told nothing of its secrets.
	gw.rules[permRunStart] = [2]string{"false", "policy/freeze"}
	if code, ans := gw.ask(t, q); code != 200 || ans["reason"] != "Denied" || ans["secrets"] != nil {
		t.Errorf("denied: %d %v", code, ans)
	}
	if code, _ := gw.ask(t, url.Values{"trigger": {"schedule"}, "secrets": {"yes"}}); code != 400 {
		t.Errorf("bad secrets: %d", code)
	}
}
