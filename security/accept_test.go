package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// owned is shop, with web of team-web, which is in group shop, and api of
// another team.
func owned() []map[string]any {
	es := shop()
	es[0]["relations"] = append(es[0]["relations"].([]any), map[string]any{"type": "ownedBy", "targetRef": "group:default/team-web"})
	return append(es, thing("Component", "api", map[string]any{}, "ownedBy group:default/team-api"))
}

func accepts(name, ns string, more map[string]any) map[string]any {
	spec := map[string]any{"owner": "team-web", "problem": "CVE-2026-1000", "appliesTo": map[string]any{"entities": []any{web}},
		"decision": "acceptRisk", "reason": "It can't be reached.", "until": "2027-01-29"}
	maps.Copy(spec, more)
	for k, v := range spec {
		if v == nil {
			delete(spec, k)
		}
	}
	e := thing("RiskAcceptance", name, spec)
	e["apiVersion"], e["metadata"] = "security.kigumi/v1", map[string]any{"name": name, "namespace": ns}
	return e
}

// has puts the RiskAcceptances es in the catalog, in place of any before.
func (w *testWorld) has(es ...map[string]any) {
	w.mu.Lock()
	w.entities = slices.DeleteFunc(slices.Clone(w.entities), func(e map[string]any) bool { return e["kind"] == "RiskAcceptance" })
	w.entities = append(w.entities, es...)
	w.mu.Unlock()
	w.s.accepts.Invalidate()
	w.step()
}

func acceptWorld(t *testing.T, env *storetest.Env) *testWorld {
	w := newTestWorld(t, env.Open(t), owned()...)
	w.configure(`"globalNamespaces": ["kigumi-system"]`)
	w.deploy(prod, "1.0", digest("a"))
	return w
}

func (w *testWorld) configure(more string) {
	w.t.Helper()
	if err := w.s.applyConfig([]byte(`{"kev": {"source": "off"}, "epss": {"source": "off"}, ` + more + `}`)); err != nil {
		w.t.Fatal(err)
	}
}

func (w *testWorld) audited(from int) (out []string) {
	for _, e := range contracts.AuditEvents()[from:] {
		why, _ := e.Data["why"].(string)
		out = append(out, strings.TrimSpace(strings.TrimPrefix(e.Type, "security.risk.")+" "+e.Resource["name"]+" "+why))
	}
	return out
}

// TestAccepted: a decision takes the problem out of what counts until its
// last day, and each change of it is in the audit log.
func TestAccepted(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		from := len(contracts.AuditEvents())
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"), vuln("CVE-2026-1001", findings.High, "b@1"))
		w.has()
		if f := w.facts(w.s, web); f["fixSoon"] != 1.0 || f["accepted"] != 0.0 {
			t.Fatalf("before: %v", f)
		}
		w.has(accepts("a", "default", nil))
		for _, ref := range []string{web, prod} {
			if f := w.facts(w.s, ref); f["fixSoon"] != 0.0 || f["critical"] != 0.0 || f["accepted"] != 1.0 || f["high"] != 1.0 {
				t.Errorf("%s, accepted: %v", ref, f)
			}
		}
		// While the catalog starts, the last known stays, on another replica
		// too, and no new one counts.
		w.partly = true
		other := w.replica(w.s.db)
		was, wasE := w.s, w.e
		w.s, w.e = other, other.newEngine()
		w.configure(`"globalNamespaces": ["kigumi-system"]`)
		w.s.pending.Miss()
		if err := w.e.work(t.Context()); err == nil {
			t.Error("a catalog that isn't complete is fine")
		}
		if len(w.e.accepted) != 1 {
			t.Errorf("a new replica has %d accepted", len(w.e.accepted))
		}
		w.partly = false
		w.s, w.e = was, wasE

		w.has(accepts("a", "default", map[string]any{"until": "2027-01-10"}))
		w.later(11 * 24 * time.Hour) // 10 January, its last day
		w.step()
		if st := w.standing(web); st.Accepted != 1 {
			t.Errorf("on its last day: %+v", st)
		}
		w.later(24 * time.Hour)
		w.step()
		if st := w.standing(web); st.Accepted != 0 || st.FixSoon != 1 {
			t.Errorf("after its last day: %+v", st)
		}
		w.has(accepts("a", "default", map[string]any{"until": "2027-02-10"}))
		w.has(accepts("a", "default", map[string]any{"until": "2027-02-10", "reason": ""}))
		w.has(accepts("a", "default", map[string]any{"until": "2027-02-10"}))
		w.has()
		want := []string{"accepted a", "changed a", "ended a expired", "accepted a", "ended a invalid", "accepted a", "ended a removed"}
		if got := w.audited(from); !slices.Equal(got, want) {
			t.Errorf("audited %q, want %q", got, want)
		}
	})
}

// Nothing is accepted while the audit log can't take it.
func TestAcceptedOnlyAudited(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.step()
		contracts.AuditStatus(503)
		defer contracts.AuditStatus(200)
		w.entities = append(w.entities, accepts("a", "default", nil))
		w.s.accepts.Invalidate()
		if err := w.e.work(t.Context()); err == nil || w.standing(web).Accepted != 0 {
			t.Errorf("accepted without a trace: %v, %+v", err, w.standing(web))
		}
		contracts.AuditStatus(200)
		w.step()
		if st := w.standing(web); st.Accepted != 1 {
			t.Errorf("once it is recorded: %+v", st)
		}
	})
}

// TestWhoCanAccept: a team decides about its own, administrators about all.
func TestWhoCanAccept(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		match := map[string]any{"match": map[string]any{"kinds": []any{"component", "instance"}}}
		for _, c := range []struct {
			name, ns string
			more     map[string]any
			counts   bool
		}{
			{"its team", "default", nil, true},
			{"a parent group", "default", map[string]any{"owner": "shop"}, true},
			{"another team", "default", map[string]any{"owner": "team-api"}, false},
			{"another team with a selector", "default", map[string]any{"owner": "team-api", "appliesTo": match}, false},
			{"its team with a selector", "default", map[string]any{"appliesTo": match}, true},
			{"administrators", "kigumi-system", map[string]any{"owner": "admins"}, true},
			{"administrators with a selector", "kigumi-system", map[string]any{"owner": "admins", "appliesTo": match}, true},
			{"for an instance, which is its component's team's", "default", map[string]any{"appliesTo": map[string]any{"entities": []any{prod}}}, true},
		} {
			w.has(accepts("a", c.ns, c.more))
			if st := w.standing(web); (st.Accepted == 1) != c.counts || (st.FixSoon == 1) == c.counts {
				t.Errorf("%s: %+v", c.name, st)
			}
		}
	})
}

// TestAcceptedElsewhere: a problem accepted for one instance is open while
// another has it.
func TestAcceptedElsewhere(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		w.deploy(dev, "1.0", digest("a"))
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.has(accepts("a", "default", map[string]any{"appliesTo": map[string]any{"entities": []any{prod}}}))
		if a, b, all := w.standing(prod), w.standing(dev), w.standing(web); a.Accepted != 1 || b.Plan != 1 || all.Plan != 1 || all.FixSoon != 0 || all.Accepted != 0 {
			t.Errorf("prod %+v\ndev %+v\nall %+v", a.counts, b.counts, all.counts)
		}
	})
}

// TestWorse: when an accepted problem gets more urgent, the shorter limit
// counts from that day; once it is attacked only administrators can decide.
func TestWorse(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		image := imageName + "@" + digest("a")
		w.scan("scans", image, vulnerabilities, vuln("CVE-2026-1000", findings.High, "a@1"))
		w.has(accepts("a", "default", map[string]any{"until": "2027-10-01"}))
		if st := w.standing(web); st.Accepted != 1 {
			t.Fatalf("at Plan: %+v", st)
		}
		w.later(10 * 24 * time.Hour)
		w.scan("scans", image, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.step()
		if o := w.standing(web).Outcomes["riskacceptance.security.kigumi:default/a"]; o.Why != "" || o.Ends != dayOf(w.now)+90 {
			t.Errorf("at Fix soon: %+v, today %d", o, dayOf(w.now))
		}
		w.later(91 * 24 * time.Hour)
		w.scan("scans", image, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.step()
		if st := w.standing(web); st.FixSoon != 1 || st.Accepted != 0 {
			t.Errorf("91 days on: %+v", st)
		}
		// Attacked.
		attacked := func() {
			body, _, err := takeList(listKEV, strings.NewReader(strings.ReplaceAll(someKEV, "CVE-2026-111497", "CVE-2026-1000")))
			if err != nil {
				t.Fatal(err)
			}
			l, err := (&lists{}).with(listKEV, body)
			if err != nil {
				t.Fatal(err)
			}
			w.s.lists.Store(l)
			w.s.usedLists[listKEV] = -1
		}
		attacked()
		today := time.Unix(int64(dayOf(w.now))*86400, 0).UTC()
		until := func(days int) string { return today.AddDate(0, 0, days).Format(time.DateOnly) }
		w.has(accepts("a", "default", map[string]any{"until": until(5)}))
		if st := w.standing(web); st.FixNow != 1 || st.Accepted != 0 {
			t.Errorf("a team accepts what is attacked: %+v", st)
		}
		w.has(accepts("a", "kigumi-system", map[string]any{"owner": "admins", "until": until(5)}))
		if st := w.standing(web); st.FixNow != 0 || st.Accepted != 1 {
			t.Errorf("administrators can't: %+v", st)
		}
	})
}

// TestCovers: a decision is about one problem, in the packages and files it
// names.
func TestCovers(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		secret := func(path string) findings.Finding {
			return findings.Finding{Kind: findings.Secret, ID: "aws-key", Title: "AWS key", Severity: findings.High, Location: &findings.Location{Path: path, Line: 1}}
		}
		known := vuln("GHSA-aaaa-bbbb-cccc", findings.Critical, "a@1")
		known.Aliases = []string{"CVE-2026-1000"}
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, known, vuln("CVE-2026-1000", findings.Critical, "b@1"))
		w.scan("scans", code, []findings.Kind{findings.Secret}, secret("services/web/testdata/k"), secret("services/web/main.go"))
		for _, c := range []struct {
			name string
			more map[string]any
			n    int
		}{
			{"all packages", nil, 2},
			{"by its other name", map[string]any{"problem": "ghsa-aaaa-bbbb-cccc"}, 1},
			{"one package", map[string]any{"packages": []any{"pkg:npm/b"}}, 1},
			{"another package", map[string]any{"packages": []any{"pkg:npm/c"}}, 0},
			{"another problem", map[string]any{"problem": "CVE-2026-10"}, 0},
			{"a secret without its file", map[string]any{"problem": "aws-key"}, 0},
			{"a secret in a folder", map[string]any{"problem": "aws-key", "files": []any{"services/web/testdata/"}}, 1},
			{"a secret in a file", map[string]any{"problem": "aws-key", "files": []any{"services/web/main.go"}}, 1},
			{"part of a file's name", map[string]any{"problem": "aws-key", "files": []any{"services/web/main"}}, 0},
		} {
			c.more = maps.Clone(c.more)
			if c.more == nil {
				c.more = map[string]any{}
			}
			c.more["owner"] = "admins"
			c.more["until"] = "2027-01-10"
			w.has(accepts("a", "kigumi-system", c.more))
			if st := w.standing(web); st.Accepted != c.n {
				t.Errorf("%s: %+v, want %d accepted", c.name, st.counts, c.n)
			}
		}
	})
}

// TestDecidedInTools: what somebody decided in a tool counts, but never for
// what has to be fixed now, unless the config says so.
func TestDecidedInTools(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		f := vuln("CVE-2026-1000", findings.Critical, "a@1")
		f.Decision = &findings.Decision{State: findings.Accepted, Reason: "Fine."}
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, f)
		key := findings.Finding{Kind: findings.Secret, ID: "aws-key", Title: "AWS key", Severity: findings.High, Location: &findings.Location{Path: "services/web/.env"}, Decision: f.Decision}
		w.scan("scans", code, []findings.Kind{findings.Secret}, key)
		w.step()
		if st := w.standing(web); st.InTools != 1 || st.FixNow != 1 || st.FixSoon != 0 {
			t.Errorf("as it is: %+v", st.counts)
		}
		w.configure(`"acceptance": {"fromToolsFixNow": true}`)
		w.step()
		if st := w.standing(web); st.InTools != 2 {
			t.Errorf("also at Fix now: %+v", st.counts)
		}
		w.configure(`"acceptance": {"fromTools": false}`)
		w.step()
		if st := w.standing(web); st.InTools != 0 || st.FixNow != 1 || st.FixSoon != 1 {
			t.Errorf("not at all: %+v", st.counts)
		}
	})
}

func (w *testWorld) validate(mode, who string, es ...map[string]any) []string {
	w.t.Helper()
	b, _ := json.Marshal(map[string]any{"mode": mode, "entities": es})
	req := httptest.NewRequest("POST", "/_kigumi/cap/entity-validator.v1/validate", strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+testToken)
	if who != "" {
		req.Header.Set("X-Kigumi-Identity", who)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(w.s).ServeHTTP(rec, req)
	var out struct {
		Items []struct{ Problems []validated }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		w.t.Fatalf("validate: %d %s", rec.Code, rec.Body)
	}
	var got []string
	for _, i := range out.Items {
		for _, p := range i.Problems {
			got = append(got, fmt.Sprintf("%s %s: %s", p.Severity, p.Field, p.Message))
		}
	}
	return got
}

func TestValidate(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.scan("scans", code, []findings.Kind{findings.Secret}, findings.Finding{Kind: findings.Secret, ID: "aws-key", Title: "AWS key", Severity: findings.High, Location: &findings.Location{Path: "services/web/.env"}})
		w.has(accepts("other", "default", map[string]any{"problem": "CVE-2026-7"}))
		for _, c := range []struct {
			name string
			more map[string]any
			want string // of the first problem, "" for none
		}{
			{"fine", nil, ""},
			{"no owner", map[string]any{"owner": ""}, "error spec.owner"},
			{"a wildcard", map[string]any{"problem": "CVE-*"}, "error spec.problem"},
			{"a package with a version", map[string]any{"packages": []any{"pkg:npm/a@1"}}, "error spec.packages[0]"},
			{"a file outside", map[string]any{"files": []any{"a/../../b"}}, "error spec.files[0]"},
			{"both ways", map[string]any{"appliesTo": map[string]any{"entities": []any{web}, "match": map[string]any{"kinds": []any{"component"}}}}, "error spec.appliesTo"},
			{"for a group", map[string]any{"appliesTo": map[string]any{"entities": []any{"group:default/x"}}}, "error spec.appliesTo.entities[0]"},
			{"a selector by who looks", map[string]any{"appliesTo": map[string]any{"match": map[string]any{"kinds": []any{"component"}, "owners": []any{"me"}}}}, "error spec.appliesTo.match"},
			{"a selector of other kinds", map[string]any{"appliesTo": map[string]any{"match": map[string]any{"kinds": []any{"user"}}}}, "error spec.appliesTo.match"},
			{"another decision", map[string]any{"decision": "maybe"}, "error spec.decision"},
			{"no reason", map[string]any{"reason": " "}, "error spec.reason"},
			{"a risk without an end", map[string]any{"until": nil}, "error spec.until"},
			{"not affected needs none", map[string]any{"until": nil, "decision": "notAffected"}, ""},
			{"over", map[string]any{"until": "2026-12-29"}, "warning spec.until: it has ended"},
			{"too long at any level", map[string]any{"until": "2028-12-29"}, "error spec.until: a risk can be accepted for at most 365 days"},
			{"too long at this one", map[string]any{"until": "2027-06-30"}, "error spec: the problem is Fix soon in component:default/web, where a risk can be accepted for 90 days, so only until 2027-03-30"},
			{"a plain link", map[string]any{"link": "http://x.example.com"}, "error spec.link"},
			{"an unknown field", map[string]any{"for": "ever"}, "error spec:"},
			{"another team's", map[string]any{"owner": "team-api"}, "error spec.appliesTo.entities[0]: group:default/team-api doesn't own component:default/web"},
			{"what isn't there", map[string]any{"appliesTo": map[string]any{"entities": []any{"component:default/none"}}}, "warning spec.appliesTo.entities[0]: the catalog has no"},
			{"what nothing has", map[string]any{"problem": "CVE-2026-9"}, "warning spec.problem: nothing it is for has this problem"},
			{"what is decided already", map[string]any{"problem": "CVE-2026-7"}, "warning spec.problem: there is already a decision about it: riskacceptance.security.kigumi:default/other"},
			{"a selector", map[string]any{"appliesTo": map[string]any{"match": map[string]any{"kinds": []any{"component"}}}}, "warning spec.appliesTo.match: it is for 1 of"},
			{"at Fix now", map[string]any{"problem": "aws-key", "files": []any{"services/web/"}, "until": "2027-01-05"}, "error spec: the problem is Fix now in component:default/web, where only administrators"},
		} {
			got := w.validate("check", "alice", accepts("new", "default", c.more))
			if c.want == "" && len(got) > 0 || c.want != "" && (len(got) == 0 || !strings.HasPrefix(got[0], c.want)) {
				t.Errorf("%s: %q, want %q", c.name, got, c.want)
			}
		}
		if got := w.validate("check", "alice", accepts("new", "kigumi-system", map[string]any{"owner": "admins", "problem": "aws-key", "until": "2027-01-05"})); len(got) != 1 || !strings.Contains(got[0], "name it in files") {
			t.Errorf("a secret without its file: %q", got)
		}
		// Who can't see a service's problems can't find them out this way.
		for _, who := range []string{"mallory", ""} {
			a := w.validate("check", who, accepts("new", "default", map[string]any{"until": "2027-06-30"}))
			b := w.validate("check", who, accepts("new", "default", map[string]any{"until": "2027-06-30", "problem": "CVE-2026-9"}))
			if len(a) != 1 || !slices.Equal(a, b) || !strings.Contains(a[0], "security.finding.read") {
				t.Errorf("%q is told %q of one it has and %q of one it doesn't", who, a, b)
			}
		}
	})
}

// What the catalog shows of its own ones names no service and no level.
func TestValidateLoaded(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.scan("scans", code, []findings.Kind{findings.Secret}, findings.Finding{Kind: findings.Secret, ID: "aws-key", Title: "AWS key", Severity: findings.High, Location: &findings.Location{Path: "services/web/.env"}})
		for _, c := range []struct {
			more map[string]any
			want string
		}{
			{nil, ""},
			{map[string]any{"until": "2027-06-30"}, "warning spec.until: in 1 of the 1 it is for it ends earlier"},
			{map[string]any{"problem": "aws-key", "files": []any{"services/web/"}}, "error spec: it isn't applied in 1 of the 1 it is for: only administrators"},
			{map[string]any{"problem": "CVE-2026-9"}, "warning spec.problem: nothing it is for"},
		} {
			a := accepts("a", "default", c.more)
			if got := w.validate("load", "", a); c.want != "" && len(got) != 0 {
				t.Errorf("before anybody looked: %q", got)
			}
			w.has(a)
			got := w.validate("load", "", a)
			if c.want == "" && len(got) > 0 || c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.want)) {
				t.Errorf("%v: %q, want %q", c.more, got, c.want)
			}
			if strings.Contains(strings.Join(got, ""), "web") || strings.Contains(strings.Join(got, ""), "Fix ") {
				t.Errorf("it tells everyone too much: %q", got)
			}
			w.has()
		}
	})
}
