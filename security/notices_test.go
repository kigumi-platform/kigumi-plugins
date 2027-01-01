package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// hears lets the time pass, and answers what was sent then.
func (w *testWorld) hears(tl *teller, after time.Duration) []string {
	w.t.Helper()
	w.later(after)
	w.step()
	w.sent, tl.wait = nil, time.Time{}
	if err := tl.step(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, n := range w.sent {
		s := fmt.Sprintf("%v %v %v: %v | %v | %v", n["to"], n["topic"], n["severity"], n["title"], n["body"], n["link"])
		if strings.Contains(strings.ToUpper(s), "CVE-") {
			w.t.Errorf("it names a problem: %s", s)
		}
		out = append(out, s)
	}
	return out
}

func (w *testWorld) told(what string, got []string, parts ...string) {
	w.t.Helper()
	if len(got) != len(parts) {
		w.t.Fatalf("%s: %d notifications, want %d: %q", what, len(got), len(parts), got)
	}
	for i, p := range parts {
		for _, s := range strings.Split(p, "&&") {
			if !strings.Contains(got[i], strings.Trim(s, " ")) {
				w.t.Errorf("%s: no %q in %q", what, s, got[i])
			}
		}
	}
}

func secret(file string) findings.Finding {
	return findings.Finding{Kind: findings.Secret, ID: "a-token", Title: "A token", Severity: findings.High, Location: &findings.Location{Path: file, Line: 1}}
}

func TestNotices(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		db := env.Open(t)
		w := newTestWorld(t, db, shop()...)
		tl := &teller{s: w.s}
		both := []findings.Kind{findings.Vulnerability, findings.Secret}
		w.deploy(prod, "1.0", digest("a"))
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"), vuln("CVE-2026-2", findings.Critical, "y@1"), vuln("CVE-2026-3", findings.Low, "z@1"))

		if err := tl.step(t.Context()); err != nil || len(w.sent) != 0 {
			t.Fatalf("told before anything was looked at: %v %v", w.sent, err)
		}
		w.told("the first start", w.hears(tl, 0), "[group:default/team-web] new-problems warning: 2 new security problems to fix soon in web && web: 2 new, the first due Jan 29, 2027. && /safe/?level=fixSoon&owner=group%3Adefault%2Fteam-web&show=problems")
		w.told("the same", w.hears(tl, 48*time.Hour))

		// What is to be fixed now is told at once, and by any replica once.
		w.scan("scans", code, both, secret("services/web/a.env"))
		w.told("a secret", w.hears(tl, time.Minute), "fix-now danger: 1 security problem to fix now in web && web: 1 to fix, due Jan 8, 2027. && level=fixNow")
		w.told("another replica", w.hears(&teller{s: w.replica(db)}, 2*time.Hour))
		tl = &teller{s: w.s}

		// One more on the same day waits, then comes alone.
		w.scan("scans", code, both, secret("services/web/a.env"), secret("services/web/b.env"))
		w.told("one more", w.hears(tl, 2*time.Hour), "1 security problem to fix now in web")
		w.scan("scans", code, both, secret("services/web/a.env"), secret("services/web/b.env"), secret("services/web/c.env"))
		w.told("too soon", w.hears(tl, 10*time.Minute))
		w.told("an hour later", w.hears(tl, time.Hour), "1 security problem to fix now in web")

		// One that was gone for a few days isn't new.
		w.scan("scans", code, both, secret("services/web/a.env"), secret("services/web/b.env"))
		w.told("one fixed", w.hears(tl, 24*time.Hour))
		w.scan("scans", code, both, secret("services/web/a.env"), secret("services/web/b.env"), secret("services/web/c.env"), secret("services/web/d.env"))
		w.told("back with a new one", w.hears(tl, 24*time.Hour), "1 security problem to fix now in web")

		// A new owner has heard of none of them.
		w.owners = map[string]string{web: "user:default/alice"}
		w.told("a new owner", w.hears(tl, time.Hour), "[user:default/alice] fix-now&&4 security problems", "[user:default/alice] new-problems")
		w.owners[web] = "serviceaccount:default/ci"
		w.told("a service account", w.hears(tl, 48*time.Hour))
	})
}

// Late problems are told each week, for all services together.
func TestNoticesLate(t *testing.T) {
	w := newTestWorld(t, storeOf(t), append(shop(), thing("Component", "api", map[string]any{}))...)
	tl := &teller{s: w.s}
	w.deploy(prod, "1.0", digest("a"))
	w.deploy("component:default/api", "1.0", digest("a"))
	scan := func() {
		w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"))
	}
	scan()
	w.told("new", w.hears(tl, 0), "2 new security problems to fix soon in 2 services&&api: 1 new, the first due Jan 29, 2027.&&web: 1 new")
	scan()
	w.told("on the last day", w.hears(tl, 30*24*time.Hour))
	scan()
	w.told("late", w.hears(tl, 24*time.Hour), "late warning: 2 security problems are late in 2 services&&api: 1 late.\nweb: 1 late.&&late=true")
	scan()
	w.told("the next day", w.hears(tl, 24*time.Hour))
	scan()
	w.told("the next week", w.hears(tl, 6*24*time.Hour), "late warning")
}

func TestNoticesNotScanned(t *testing.T) {
	w := newTestWorld(t, storeOf(t), append(shop(), thing("Component", "api", map[string]any{}))...)
	tl := &teller{s: w.s}
	w.deploy("component:default/api", "1.0", digest("b")) // never scanned, which the page shows
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities)
	w.told("scanned", w.hears(tl, 0))
	w.told("too old", w.hears(tl, 11*24*time.Hour))
	w.told("for some days", w.hears(tl, 3*24*time.Hour), "not-scanned warning: web isn't scanned any more && web: no scan counts since Jan 10, 2027. && show=notScanned")
	w.told("once", w.hears(tl, 14*24*time.Hour))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities)
	w.told("scanned again", w.hears(tl, 24*time.Hour))
	w.hears(tl, 11*24*time.Hour)
	w.told("it stopped again", w.hears(tl, 3*24*time.Hour), "web isn't scanned any more")
}

func TestNoticesAccepted(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := acceptWorld(t, env)
		tl := &teller{s: w.s}
		scan := func() {
			w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "x@1"))
		}
		scan()
		w.step()
		w.has(accepts("cve-2026-1000", "default", map[string]any{"until": "2027-01-20"}), accepts("old", "default", map[string]any{"until": "2026-11-01"}))
		w.told("weeks before", w.hears(tl, 0))
		scan()
		w.told("two weeks before", w.hears(tl, 7*24*time.Hour), "[group:default/team-web] acceptance-ending warning: An accepted risk ends in 14 days for web&&web: counts until Jan 20, 2027. Fix the problem, or decide again.&&show=accepted")
		scan()
		w.told("once", w.hears(tl, 48*time.Hour))
		scan()
		w.hears(tl, 13*24*time.Hour) // the day after
		got := w.sent
		found := false
		for _, n := range got {
			found = found || n["topic"] == topicAccepted && n["title"] == "An accepted risk has ended for web" && strings.Contains(n["link"].(string), "show=problems")
		}
		if !found {
			t.Errorf("nobody heard that it ended: %v", got)
		}
	})
}

// Only the topics that are on are sent.
func TestNoticesOff(t *testing.T) {
	w := newTestWorld(t, storeOf(t), shop()...)
	tl := &teller{s: w.s}
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"))
	w.scan("scans", code, []findings.Kind{findings.Secret}, secret("services/web/a.env"))
	w.configure(`"notify": {"topics": []}`)
	w.told("none", w.hears(tl, 0))
	w.configure(`"notify": {"topics": ["fix-now"]}`)
	w.told("one", w.hears(tl, 0), "fix-now")
}

// Nothing is lost while notifications aren't taken, or nobody sends them.
func TestNoticesAway(t *testing.T) {
	w := newTestWorld(t, storeOf(t), shop()...)
	tl := &teller{s: w.s}
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"))
	w.step()
	w.down[notifyCapability] = true
	if err := tl.step(t.Context()); err == nil || !tl.wait.After(w.now) {
		t.Errorf("no error, or it isn't left alone: %v %v", err, tl.wait)
	}
	w.down[notifyCapability] = false
	w.told("back", w.hears(tl, time.Minute), "new-problems")
}
