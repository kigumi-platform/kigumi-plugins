package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	ghSecret  = "github-webhook-secret-1"
	ghSecret2 = "github-webhook-secret-2"
	hookPath  = "/_kigumi/cap/cdevents.v1/hooks/default/github"
	ghRef     = hookKind + ":default/github"
)

// githubHook is dev's IncomingWebhook for GitHub's workflow runs, with
// verify and allowedSources as given.
func githubHook(name, verify, sources string) string {
	return `{"metadata": {"namespace": "default", "name": "` + name + `"}, "spec": {
		"owner": "group:default/dev", "serviceAccount": "serviceaccount:default/ci-dev",
		"verify": ` + verify + `, "allowedSources": ` + sources + `,
		"mappings": [{
			"when": "headers['x-github-event'] == 'workflow_run' && body.action == 'completed'",
			"type": "pipelinerun.finished",
			"id": "headers['x-github-delivery']",
			"entity": "'component:default/' + body.repository.name",
			"subject": "string(body.workflow_run.id)",
			"fields": {"outcome": "body.workflow_run.conclusion", "name": "body.workflow_run.name", "url": "body.workflow_run.html_url"}
		}]}}`
}

// hookRig is a rig with secrets in dev's folder and the given hooks.
func hookRig(t *testing.T, hooks ...string) *rig {
	g := newRig(t)
	dir := filepath.Join(g.dir, "secrets", "default", "dev")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"gh": ghSecret + "\n" + ghSecret2 + "\n", "sw": "whsec_" + base64.StdEncoding.EncodeToString([]byte("standard-webhooks-key-32-bytes!!")),
		"gl": "gitlab-token-value", "basic": "tool:tool-password"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g.mu.Lock()
	g.hooks = hooks
	g.mu.Unlock()
	g.configure(`{"secretsDir": "` + filepath.Join(g.dir, "secrets") + `"}`)
	return g
}

func workflowRun(conclusion string) string {
	return `{"action": "completed", "repository": {"name": "receipts"},
		"workflow_run": {"id": 42, "name": "build", "conclusion": "` + conclusion + `", "html_url": "https://github.com/acme/receipts/actions/runs/42"}}`
}

func ghSign(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// deliver posts body to path as a tool does: no identity, headers given.
func (g *rig) deliver(path string, h http.Header, body string) int {
	g.t.Helper()
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/json")
	}
	if h.Get("X-Forwarded-For") == "" {
		h.Set("X-Forwarded-For", "192.0.2.10")
	}
	rec := g.do("POST", path, "", h, body)
	if rec.Code >= 400 && rec.Code != http.StatusUnauthorized && testing.Verbose() {
		g.t.Logf("%s: %d %s", path, rec.Code, rec.Body)
	}
	return rec.Code
}

func TestHookGitHub(t *testing.T) {
	g := hookRig(t, githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`))
	body := workflowRun("success")
	gh := func(event, delivery, sig string) http.Header {
		return http.Header{"X-Github-Event": {event}, "X-Github-Delivery": {delivery}, "X-Hub-Signature-256": {sig}}
	}
	if code := g.deliver(hookPath, gh("workflow_run", "d1", ghSign(ghSecret, body)), body); code != http.StatusAccepted {
		t.Fatalf("delivery: %d", code)
	}
	ev := g.published(1)[0]
	data := ev["data"].(map[string]any)
	if ev["subject"] != receipts || ev["type"] != "cdevents.pipelinerun.finished.v1" || data["outcome"] != "success" || data["name"] != "build" ||
		data["via"] != ghRef || data["sentBy"] != "serviceaccount:default/ci-dev" || data["subject"].(map[string]any)["id"] != "42" {
		t.Errorf("published %v", ev)
	}

	// GitHub retries a delivery with its id: one event.
	if code := g.deliver(hookPath, gh("workflow_run", "d1", ghSign(ghSecret, body)), body); code != http.StatusOK {
		t.Errorf("redelivery: %d", code)
	}
	// The next secret, while the old one is being rotated out.
	b2 := workflowRun("failure")
	if code := g.deliver(hookPath, gh("workflow_run", "d2", ghSign(ghSecret2, b2)), b2); code != http.StatusAccepted {
		t.Errorf("second secret: %d", code)
	}
	// What no mapping takes is dropped.
	if code := g.deliver(hookPath, gh("ping", "d3", ghSign(ghSecret, `{"zen": "hi"}`)), `{"zen": "hi"}`); code != http.StatusNoContent {
		t.Errorf("ping: %d", code)
	}
	// A form, as GitHub sends when asked.
	form := "payload=" + url.QueryEscape(workflowRun("cancelled"))
	h := gh("workflow_run", "d4", ghSign(ghSecret, form))
	h.Set("Content-Type", "application/x-www-form-urlencoded")
	if code := g.deliver(hookPath, h, form); code != http.StatusAccepted {
		t.Errorf("form: %d", code)
	}
	g.published(3)

	// Refused alike: a wrong signature, none, and a hook that isn't there.
	for name, c := range map[string]struct {
		path string
		h    http.Header
	}{
		"wrong":   {hookPath, gh("workflow_run", "d5", ghSign("not-the-secret-at-all", body))},
		"none":    {hookPath, http.Header{"X-Github-Event": {"workflow_run"}, "X-Github-Delivery": {"d6"}}},
		"tamper":  {hookPath, gh("workflow_run", "d7", ghSign(ghSecret, body+" "))},
		"no hook": {"/_kigumi/cap/cdevents.v1/hooks/default/nothing", gh("workflow_run", "d8", ghSign(ghSecret, body))},
	} {
		if code := g.deliver(c.path, c.h, body); code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, code)
		}
	}
	// Refusals are audited a minute at a time, one event per hook and
	// address.
	g.s.refused.flush(context.Background(), g.s)
	var refused []map[string]any
	for _, a := range g.waitAudits(6) { // four sends, two refusal events
		if a.Type == auditRefuse {
			refused = append(refused, a.Data)
		}
	}
	counts := map[string]float64{}
	for _, d := range refused {
		w, _ := d["webhook"].(string)
		counts[w] = d["count"].(float64)
	}
	if len(refused) != 2 || counts[ghRef] != 3 || counts[""] != 1 {
		t.Errorf("refusals %v", refused)
	}
}

func TestHookSources(t *testing.T) {
	g := hookRig(t, githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `["198.51.100.0/24", "2001:db8::1"]`))
	body := workflowRun("success")
	h := func(from, id string) http.Header {
		return http.Header{"X-Github-Event": {"workflow_run"}, "X-Github-Delivery": {id}, "X-Hub-Signature-256": {ghSign(ghSecret, body)}, "X-Forwarded-For": {from}}
	}
	if code := g.deliver(hookPath, h("198.51.100.7, 10.0.0.1", "s1"), body); code != http.StatusAccepted {
		t.Errorf("allowed: %d", code)
	}
	if code := g.deliver(hookPath, h("2001:db8::1", "s2"), body); code != http.StatusAccepted {
		t.Errorf("allowed v6: %d", code)
	}
	if code := g.deliver(hookPath, h("203.0.113.9", "s3"), body); code != http.StatusUnauthorized {
		t.Errorf("elsewhere: %d", code)
	}
}

func TestHookVerifyTypes(t *testing.T) {
	plain := func(name, verify string) string {
		return `{"metadata": {"namespace": "default", "name": "` + name + `"}, "spec": {
			"owner": "group:default/dev", "serviceAccount": "serviceaccount:default/ci-dev", "verify": ` + verify + `,
			"mappings": [{"type": "service.deployed", "id": "body.id", "entity": "'component:default/receipts'", "fields": {"environment": "body.env"}}]}}`
	}
	g := hookRig(t,
		plain("sw", `{"type": "standardWebhooks", "standardWebhooks": {"secret": "sw"}}`),
		plain("gl", `{"type": "token", "token": {"secret": "gl", "header": "X-Gitlab-Token"}}`),
		plain("bearer", `{"type": "token", "token": {"secret": "gl"}}`),
		plain("basic", `{"type": "basic", "basic": {"secret": "basic"}}`),
	)
	path := func(n string) string { return "/_kigumi/cap/cdevents.v1/hooks/default/" + n }
	body := func(id string) string { return `{"id": "` + id + `", "env": "prod"}` }

	swSign := func(id string, at time.Time, b string) http.Header {
		ts := strconv.FormatInt(at.Unix(), 10)
		m := hmac.New(sha256.New, []byte("standard-webhooks-key-32-bytes!!"))
		fmt.Fprintf(m, "%s.%s.%s", id, ts, b)
		return http.Header{"Webhook-Id": {id}, "Webhook-Timestamp": {ts}, "Webhook-Signature": {"v1,bm90aGluZw== v1," + base64.StdEncoding.EncodeToString(m.Sum(nil))}}
	}
	for name, c := range map[string]struct {
		path string
		h    http.Header
		body string
		want int
	}{
		"standard":            {path("sw"), swSign("m1", g.now, body("1")), body("1"), http.StatusAccepted},
		"standard too old":    {path("sw"), swSign("m2", g.now.Add(-6*time.Minute), body("2")), body("2"), http.StatusUnauthorized},
		"standard tampered":   {path("sw"), swSign("m3", g.now, body("3")), body("3x"), http.StatusUnauthorized},
		"gitlab":              {path("gl"), http.Header{"X-Gitlab-Token": {"gitlab-token-value"}}, body("4"), http.StatusAccepted},
		"gitlab wrong":        {path("gl"), http.Header{"X-Gitlab-Token": {"gitlab-token-valuf"}}, body("5"), http.StatusUnauthorized},
		"bearer":              {path("bearer"), http.Header{"X-Kigumi-Webhook-Authorization": {"Bearer gitlab-token-value"}}, body("6"), http.StatusAccepted},
		"bearer no scheme":    {path("bearer"), http.Header{"X-Kigumi-Webhook-Authorization": {"gitlab-token-value"}}, body("7"), http.StatusUnauthorized},
		"basic":               {path("basic"), http.Header{"X-Kigumi-Webhook-Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("tool:tool-password"))}}, body("8"), http.StatusAccepted},
		"basic wrong":         {path("basic"), http.Header{"X-Kigumi-Webhook-Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("tool:nope"))}}, body("9"), http.StatusUnauthorized},
		"core's credential":   {path("bearer"), http.Header{"X-Kigumi-Webhook-Authorization": {""}}, body("10"), http.StatusUnauthorized},
		"mapping gives no id": {path("gl"), http.Header{"X-Gitlab-Token": {"gitlab-token-value"}}, `{"env": "prod"}`, http.StatusUnprocessableEntity},
		"field left out":      {path("gl"), http.Header{"X-Gitlab-Token": {"gitlab-token-value"}}, `{"id": "11"}`, http.StatusAccepted},
	} {
		if code := g.deliver(c.path, c.h, c.body); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	evs := g.published(5)
	for _, ev := range evs {
		if env := ev["data"].(map[string]any)["environment"]; ev["type"] != "cdevents.service.deployed.v1" || (env != "prod" && env != nil) {
			t.Errorf("published %v", ev)
		}
	}
}

func TestHookAccount(t *testing.T) {
	// An account another team owns, and an entity the account can't send
	// about.
	other := strings.Replace(githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`), "serviceaccount:default/ci-dev", "serviceaccount:default/ci-ops", 1)
	g := hookRig(t, other)
	body := workflowRun("success")
	h := http.Header{"X-Github-Event": {"workflow_run"}, "X-Github-Delivery": {"a1"}, "X-Hub-Signature-256": {ghSign(ghSecret, body)}}
	if code := g.deliver(hookPath, h, body); code != http.StatusForbidden {
		t.Errorf("another team's account: %d", code)
	}
	g.mu.Lock()
	g.hooks = []string{strings.Replace(githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`), "body.repository.name", "'billing'", 1)}
	g.mu.Unlock()
	g.s.hooks.Invalidate()
	if code := g.deliver(hookPath, h, body); code != http.StatusForbidden {
		t.Errorf("an entity the account can't send about: %d", code)
	}
}

func TestReadHook(t *testing.T) {
	bad := map[string]string{
		"two blocks":   `{"type": "hmac", "hmac": {"secret": "gh"}, "basic": {"secret": "gh"}}`,
		"no block":     `{"type": "token"}`,
		"bad secret":   `{"type": "hmac", "hmac": {"secret": "../gh"}}`,
		"bad header":   `{"type": "token", "token": {"secret": "gh", "header": "X Y"}}`,
		"bad alg":      `{"type": "hmac", "hmac": {"secret": "gh", "algorithm": "md5"}}`,
		"unknown type": `{"type": "mtls"}`,
	}
	for name, v := range bad {
		var e hookEntity
		if err := json.Unmarshal([]byte(githubHook("x", v, `[]`)), &e); err != nil {
			t.Fatal(err)
		}
		if _, err := readHook(&e); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	for name, mod := range map[string][2]string{
		"bad source": {`"allowedSources": []`, `"allowedSources": ["nowhere"]`},
		"bad cel":    {`"id": "headers['x-github-delivery']"`, `"id": "headers["`},
		"cel type":   {`"id": "headers['x-github-delivery']"`, `"id": "1 + 2"`},
		"bad field":  {`"outcome":`, `"result":`},
		"bad type":   {`"pipelinerun.finished"`, `"pipelinerun.started"`},
		"owner":      {`"group:default/dev"`, `"user:default/bob"`},
	} {
		var e hookEntity
		if err := json.Unmarshal([]byte(strings.Replace(githubHook("x", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`), mod[0], mod[1], 1)), &e); err != nil {
			t.Fatal(name, err)
		}
		if _, err := readHook(&e); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestValidateHooks(t *testing.T) {
	g := hookRig(t)
	ent := func(name, verify, account string) json.RawMessage {
		s := strings.Replace(githubHook(name, verify, `[]`), "serviceaccount:default/ci-dev", account, 1)
		return json.RawMessage(strings.Replace(s, `{"metadata"`, `{"kind": "IncomingWebhook", "metadata"`, 1))
	}
	in, _ := json.Marshal(map[string]any{"mode": "check", "entities": []json.RawMessage{
		ent("good", `{"type": "hmac", "hmac": {"secret": "gh"}}`, "serviceaccount:default/ci-dev"),
		ent("nosecret", `{"type": "hmac", "hmac": {"secret": "missing"}}`, "serviceaccount:default/ci-dev"),
		ent("notours", `{"type": "hmac", "hmac": {"secret": "gh"}}`, "serviceaccount:default/ci-ops"),
		ent("noaccount", `{"type": "hmac", "hmac": {"secret": "gh"}}`, "serviceaccount:default/gone"),
		ent("broken", `{"type": "hmac"}`, "serviceaccount:default/ci-dev"),
	}})
	rec := g.do("POST", "/_kigumi/cap/entity-validator.v1/validate", "", http.Header{"Content-Type": {"application/json"}}, string(in))
	var out struct {
		Items []struct {
			Ref      string              `json:"ref"`
			Problems []validationProblem `json:"problems"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := map[string]string{}
	for _, it := range out.Items {
		got[it.Ref] = it.Problems[0].Message
	}
	for name, want := range map[string]string{"nosecret": "no secret missing", "notours": "is group:default/ops's", "noaccount": "no service account", "broken": "spec.verify"} {
		if !strings.Contains(got[hookKind+":default/"+name], want) {
			t.Errorf("%s: %q, want %q", name, got[hookKind+":default/"+name], want)
		}
	}
	if _, ok := got[hookKind+":default/good"]; ok || len(got) != 4 {
		t.Errorf("problems %v", got)
	}
	if rec := g.do("GET", "/_kigumi/cap/entity-validator.v1/kinds", "", nil, ""); !strings.Contains(rec.Body.String(), hookKind) {
		t.Errorf("kinds: %s", rec.Body)
	}
}

func TestReceivedTab(t *testing.T) {
	g := hookRig(t, githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`))
	body := workflowRun("success")
	gh := func(delivery, sig string) http.Header {
		return http.Header{"X-Github-Event": {"workflow_run"}, "X-Github-Delivery": {delivery}, "X-Hub-Signature-256": {sig}, "X-Kigumi-Webhook-Authorization": {"Bearer leak"}}
	}
	g.deliver(hookPath, gh("r1", ghSign(ghSecret, body)), body)
	g.deliver(hookPath, gh("r2", ghSign("not-the-secret-at-all", body)), body)
	g.deliver(hookPath, http.Header{"X-Github-Event": {"ping"}, "X-Github-Delivery": {"r3"}, "X-Hub-Signature-256": {ghSign(ghSecret, `{}`)}}, `{}`)

	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, ""); !strings.Contains(rec.Body.String(), hookKind) {
		t.Errorf("extensions: %d %s", rec.Code, rec.Body)
	}
	presence := func(who string) string {
		return g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+url.QueryEscape(ghRef), who, nil, "").Body.String()
	}
	if !strings.Contains(presence("dev-reader"), `"present":true`) || !strings.Contains(presence("ci-ops"), `"present":false`) {
		t.Errorf("presence: %s / %s", presence("dev-reader"), presence("ci-ops"))
	}

	list := g.do("GET", "/api/event-intake/received?entity="+url.QueryEscape(ghRef), "dev-reader", nil, "")
	var out struct {
		Items []struct {
			ID, Result, Message, Type, EventID, Entity string
			Inspectable                                bool
		}
		Total, Refused int
	}
	if err := json.Unmarshal(list.Body.Bytes(), &out); err != nil || list.Code != http.StatusOK {
		t.Fatalf("list: %d %s", list.Code, list.Body)
	}
	if out.Total != 3 || out.Refused != 1 || out.Items[0].Inspectable || out.Items[0].Result != resultFiltered || out.Items[1].Result != resultRefused || out.Items[1].Message != "bad_signature" ||
		out.Items[2].Result != statusAccepted || out.Items[2].Entity != receipts || out.Items[2].EventID != "r1" {
		t.Fatalf("list %+v", out)
	}
	if rec := g.do("GET", "/api/event-intake/received?entity="+url.QueryEscape(ghRef), "ci-ops", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("another team: %d", rec.Code)
	}

	detail := func(who, id string) *httptest.ResponseRecorder {
		return g.do("GET", "/api/event-intake/received/"+id+"?entity="+url.QueryEscape(ghRef), who, nil, "")
	}
	if rec := detail("dev-reader", out.Items[2].ID); rec.Code != http.StatusForbidden {
		t.Errorf("details without payload.read: %d", rec.Code)
	}
	before := len(contracts.AuditEvents())
	rec := detail("dev-lead", out.Items[2].ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("details: %d %s", rec.Code, rec.Body)
	}
	if got := contracts.AuditEvents()[before:]; len(got) != 1 || got[0].Type != "event-intake.payload.read" {
		t.Errorf("audited %v", got)
	}
	shown := rec.Body.String()
	if !strings.Contains(shown, `"authorization":["…"]`) || strings.Contains(shown, "leak") || strings.Contains(shown, ghSign(ghSecret, body)[7:]) || !strings.Contains(shown, `"workflow_run"`) || !strings.Contains(shown, "pipelinerun.finished") {
		t.Errorf("details: %s", shown)
	}
	// A refused request's body is a stranger's: headers only.
	if rec := detail("dev-lead", out.Items[1].ID); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "receipts") {
		t.Errorf("refused details: %d %s", rec.Code, rec.Body)
	}

	// Kept across a restart.
	g.start(`{"secretsDir": "` + filepath.Join(g.dir, "secrets") + `"}`)
	if rec := g.do("GET", "/api/event-intake/received?entity="+url.QueryEscape(ghRef), "dev-reader", nil, ""); !strings.Contains(rec.Body.String(), `"total":3`) {
		t.Errorf("after restart: %s", rec.Body)
	}
}

func TestReceivedFloodKeepsTools(t *testing.T) {
	g := hookRig(t, githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`))
	body := workflowRun("success")
	g.deliver(hookPath, http.Header{"X-Github-Event": {"workflow_run"}, "X-Github-Delivery": {"k1"}, "X-Hub-Signature-256": {ghSign(ghSecret, body)}}, body)
	for i := 0; i < 100; i++ {
		g.deliver(hookPath, http.Header{"X-Hub-Signature-256": {"sha256=00"}}, body)
	}
	recs, err := g.s.received.list(t.Context(), ghRef, "group:default/dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1+maxRefused || recs[len(recs)-1].Result != statusAccepted {
		t.Errorf("%d kept, oldest %+v", len(recs), recs[len(recs)-1])
	}
}

func TestShownHeaders(t *testing.T) {
	v := &verify{Type: verifyToken}
	v.Token = &struct {
		Secret string  `json:"secret"`
		Header string  `json:"header"`
		Scheme *string `json:"scheme"`
	}{Secret: "x", Header: "X-Tool-Auth"}
	got := shownHeaders(http.Header{"X-Tool-Auth": {"t"}, "X-Api-Key": {"k"}, "Cookie": {"c"}, "X-Kigumi-Identity": {"i"}, "User-Agent": {"GitHub-Hookshot"}}, v)
	if got["x-tool-auth"][0] != "…" || got["x-api-key"][0] != "…" || got["cookie"][0] != "…" || got["x-kigumi-identity"] != nil || got["user-agent"][0] != "GitHub-Hookshot" {
		t.Errorf("%v", got)
	}
}
