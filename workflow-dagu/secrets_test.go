package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

const (
	secretsDAG   = `{"dag": {"paramDefs": [{"name": "NAME", "type": "string"}, {"name": "KIGUMI_SECRETS", "type": "string", "default": ""}]}}`
	gitLocation  = `{"items": [{"field": "spec.secrets.git", "name": "git", "location": {"type": "vault", "address": "https://vault.example.com", "mount": "secret", "path": "teams/a b/github", "property": "token"}}]}`
	gitParam     = `{"git":{"address":"https://vault.example.com","mount":"secret","path":"teams/a\u0020b/github","property":"token","type":"vault"}}`
	withGit      = `"secrets": {"git": {"store": "secretstore:default/a", "key": "github", "property": "token"}}, "engine":`
	secretsStart = `{"id": "run-1", "values": {"NAME": "abc"}}`
)

func TestStartSecrets(t *testing.T) {
	wd := newWorld(t)
	wd.dag = secretsDAG
	start := func(want int, code string) string {
		t.Helper()
		wd.started = nil
		rec := wd.call("POST", startPath, secretsStart)
		if rec.Code != want || !strings.Contains(rec.Body.String(), code) || (want != 201) != (len(wd.started) == 0) {
			t.Fatalf("%d %s, started %d", rec.Code, rec.Body, len(wd.started))
		}
		if want != 201 {
			return rec.Body.String()
		}
		return wd.started[0]["params"].(string)
	}
	if p := start(201, ""); !strings.Contains(p, `"KIGUMI_SECRETS":"{}"`) || wd.secretsAsked != 0 {
		t.Errorf("none named: %s", p)
	}
	wd.entity = strings.Replace(workflowEntity, `"engine":`, withGit, 1)
	wd.secrets = gitLocation
	if v := decode(t, start(201, ""))["KIGUMI_SECRETS"]; v != gitParam {
		t.Errorf("%v", v)
	}
	// Never a field, whatever the form sends.
	if rec := wd.call("GET", describePath, ""); strings.Contains(rec.Body.String(), "KIGUMI_SECRETS") {
		t.Errorf("a field: %s", rec.Body)
	}
	if rec := wd.call("POST", startPath, `{"id": "run-2", "values": {"NAME": "abc", "KIGUMI_SECRETS": "{}"}}`); rec.Code != 422 {
		t.Errorf("sent by the form: %d", rec.Code)
	}
	wd.secrets = `{"items": [{"field": "spec.secrets.git", "name": "git", "reason": "group:default/dev can't use this store."}]}`
	if b := start(422, "secrets_unusable"); !strings.Contains(b, "secret git: group:default/dev can't use this store.") {
		t.Error(b)
	}
	// Who may not start it hears nothing of its secrets.
	wd.allow, wd.secretsAsked = false, 0
	start(403, "forbidden")
	if wd.secretsAsked != 0 {
		t.Error("asked before the permission")
	}
	wd.allow = true
	wd.secrets = ""
	start(503, "secrets_unavailable")
	// A DAG that doesn't ask for them starts without.
	wd.dag = strings.Replace(secretsDAG, "KIGUMI_SECRETS", "OTHER", 1)
	if p := start(201, ""); strings.Contains(p, "KIGUMI_SECRETS") {
		t.Error(p)
	}
}

// TestRunSecrets: a run doesn't show where its secrets are, and is retried
// or run again only while they are where it was told.
func TestRunSecrets(t *testing.T) {
	rw := newRunWorld(t)
	rw.catalog["workflow/default/place"] = `{"kind": "Workflow", "metadata": {"name": "place", "namespace": "default"}, "spec": {` + strings.TrimSuffix(withGit, `, "engine":`) + `}}`
	rw.secrets = gitLocation
	i := slices.IndexFunc(rw.d.runs, func(r fakeRun) bool { return r.id == "f1" })
	rw.d.runs[i].labels = append(slices.Clone(receiptsLabels[:3]), "kigumi-workflow=default/place")
	params := func(p string) {
		rw.d.reads["deploy-receipts/f1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "f1", "statusLabel": "failed", "params": ` + quoteJSON(p) + `}}`
	}
	params("NAME=x KIGUMI_SECRETS=" + gitParam)
	code, body := rw.get(runsPath + "/deploy-receipts~f1?entity=" + rcptRef)
	if code != 200 || !strings.Contains(body, `"NAME":"x"`) || strings.Contains(body, "KIGUMI_SECRETS") || strings.Contains(body, "vault") {
		t.Errorf("detail: %d %s", code, body)
	}
	params("NOTE=two words KIGUMI_SECRETS=" + gitParam)
	if _, body = rw.get(runsPath + "/deploy-receipts~f1?entity=" + rcptRef); !strings.Contains(body, "NOTE=two words") || strings.Contains(body, "vault") {
		t.Errorf("detail, one line: %s", body)
	}
	act := func(want int, code string) {
		t.Helper()
		for _, action := range []string{"retry", "rerun"} {
			rw.d.acted = nil
			if got, body := rw.act("deploy-receipts~f1", actionBody(action)); got != want || !strings.Contains(body, code) || (want != 200) != (len(rw.d.acted) == 0) {
				t.Errorf("%s: %d %s, want %d %s", action, got, body, want, code)
			}
		}
	}
	act(200, "")
	rw.secrets = strings.Replace(gitLocation, "teams/a b", "teams/other", 1)
	act(409, "secrets_changed")
	rw.secrets = `{"items": [{"field": "spec.secrets.git", "name": "git", "reason": "No longer shared."}]}`
	act(422, "No longer shared.")
	rw.secrets = ""
	act(503, "secrets_unavailable")
	// Dagu drops the labels of a run that ran again: nothing to check with.
	i = slices.IndexFunc(rw.d.runs, func(r fakeRun) bool { return r.id == "f1" }) // reruns came before it
	labels := rw.d.runs[i].labels
	rw.d.runs[i].labels = receiptsLabels[:3]
	act(409, "secrets_unchecked")
	rw.d.runs[i].labels = labels // refused, so nothing moved
	// One that was told of none needs nobody.
	params("NAME=x KIGUMI_SECRETS={}")
	act(200, "")
	params("NAME=x")
	act(200, "")
}

func quoteJSON(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func TestValidateSecrets(t *testing.T) {
	wd := newWorld(t)
	spec := map[string]string{"new-service": ours + strings.TrimSuffix(withGit, `, "engine":`)}
	const (
		scheduled = `"schedule": [{"expression": "0 2 * * *"}], `
		file      = `"preconditions": [{"condition": "kigumi workflow gate default/new-service --run x --secrets-file secrets.json --on-error deny"}], `
	)
	for name, c := range map[string]struct{ dag, want string }{
		"no param":         {daguDAG, "has no param KIGUMI_SECRETS"},
		"param":            {secretsDAG, ""},
		"schedule":         {strings.Replace(secretsDAG, `{"param`, `{`+scheduled+`"param`, 1), "schedule starts aren't told"},
		"schedule, gate":   {strings.Replace(secretsDAG, `{"param`, `{`+scheduled+file+`"param`, 1), ""},
		"gate, no param":   {strings.Replace(daguDAG, `{"param`, `{`+file+`"param`, 1), ""},
		"another's gate":   {strings.Replace(daguDAG, `{"param`, `{`+strings.Replace(file, "new-service", "old", 1)+`"param`, 1), "has no param"},
		"gate, no secrets": {strings.Replace(daguDAG, `{"param`, `{`+strings.Replace(file, "--secrets-file secrets.json ", "", 1)+`"param`, 1), "has no param"},
	} {
		wd.dag = c.dag
		got := validateCall(t, wd, "check", spec)["new-service"]
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "warning spec.secrets: ") || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// serveSecrets is secrets.v1, down when it has no answer.
func (wd *world) serveSecrets(t *testing.T, w http.ResponseWriter, r *http.Request) {
	wd.secretsAsked++
	if r.Header.Get("X-Kigumi-Identity") != "" || !strings.HasPrefix(r.URL.Query().Get("entity"), "workflow:default/") {
		t.Errorf("secrets asked for %q as %q", r.URL.RawQuery, r.Header.Get("X-Kigumi-Identity"))
	}
	if wd.secrets == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error": {"code": "provider_unavailable", "message": "down"}}`))
		return
	}
	w.Write([]byte(wd.secrets))
}
