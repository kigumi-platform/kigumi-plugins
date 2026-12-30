package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// mailbox takes the notifications as notify.v1 does.
type mailbox struct {
	*world
	tl     *teller
	status int // 0 takes them
	got    []map[string]any
	owners map[string]string
}

func newMailbox(w *world) *mailbox {
	m := &mailbox{world: w, tl: &teller{s: w.s}, owners: map[string]string{web: "group:default/shop", prod: "group:default/ops", dev: "group:default/ops"}}
	w.cat.others["cap/"+notifyCapability+"/notifications"] = func(_ *http.Request, b []byte) (int, any) {
		if m.status != 0 {
			return m.status, map[string]any{"error": map[string]any{"code": "x", "message": "x"}}
		}
		var in map[string]any
		json.Unmarshal(b, &in)
		m.got = append(m.got, in)
		return 202, map[string]any{"recipients": 1}
	}
	w.cat.others["cap/catalog.v1/outline"] = func(*http.Request, []byte) (int, any) {
		items := []any{}
		for ref, owner := range m.owners {
			items = append(items, map[string]any{"ref": ref, "title": "", "owner": owner, "ancestors": []string{}})
		}
		return 200, map[string]any{"items": items, "complete": true}
	}
	return m
}

// round lets the time pass, and answers what was sent then.
func (m *mailbox) round(after time.Duration) []string {
	m.t.Helper()
	if m.now = m.now.Add(after); after > 24*time.Hour {
		m.step() // what runs was looked at meanwhile
	}
	m.tl.wait = time.Time{}
	m.got = nil
	if err := m.tl.step(m.t.Context()); err != nil {
		m.t.Fatal(err)
	}
	var out []string
	for _, n := range m.got {
		out = append(out, fmt.Sprintf("%v %v %v: %v | %v", n["to"], n["topic"], n["severity"], n["title"], n["body"]))
	}
	return out
}

func (m *mailbox) want(what string, got []string, parts ...string) {
	m.t.Helper()
	if len(got) != len(parts) {
		m.t.Fatalf("%s: %d notifications, want %d: %q", what, len(got), len(parts), got)
	}
	for i, p := range parts {
		for _, s := range strings.Split(p, "&") {
			if !strings.Contains(got[i], s) {
				m.t.Errorf("%s: no %q in %q", what, s, got[i])
			}
		}
	}
}

func TestNotices(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := newWorld(t, webAndInstances()...)
		w.s.db = env.Open(t)
		m := newMailbox(w)
		w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
		w.contents[digest("a")] = php("7.4.33")
		// Nobody has looked yet, so there is no news yet either.
		m.want("before the first look", m.round(0))
		w.step()
		m.want("ended", m.round(0), "[group:default/shop] support-ended warning: PHP 7.4 isn't supported any more&Runs in web. Move to 8")
		m.want("told once", m.round(48*time.Hour))

		// Another service of the same team on the same version is no news.
		m.owners["component:default/api"] = "group:default/shop"
		w.cat.entities = append(w.cat.entities, thing("Component", "api", nil))
		w.live["component:default/api"] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
		w.s.pending.add(&w.s.pending.entities, "component:default/api")
		w.step()
		m.want("the same version again", m.round(48*time.Hour))
		// To another team it is.
		m.owners["component:default/api"] = "group:default/api"
		m.want("another team", m.round(time.Hour), "[group:default/api]&Runs in api")

		// A person who can't be reached, and nobody, are left out.
		m.owners["component:default/api"] = "serviceaccount:default/ci"
		m.want("a service account", m.round(48*time.Hour))
	})
}

// The days before the end each tell once, and only the nearest one when
// several are over already.
func TestNoticesBefore(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	m := newMailbox(w)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.contents[digest("a")] = php("7.4.33")
	left := func(days int) {
		until := w.now.AddDate(0, 0, days).Format(day)
		w.cat.entities = append(webAndInstances(), softwareSupport("php", map[string]any{"software": "php", "versions": []any{map[string]any{"version": "7.4", "supportedUntil": until, "reason": "x"}}}))
		w.s.support.Invalidate()
	}
	left(200)
	w.step()
	m.want("200 days", m.round(0))
	left(170)
	m.want("170 days", m.round(0), "support-ending info: Support for PHP 7.4 ends in 170 days&supported until&(in 170 days). Runs in web.")
	// The date stays from here on, and the days go by.
	m.want("the next day", m.round(24*time.Hour))
	m.want("89 days", m.round(80*24*time.Hour), "info: Support for PHP 7.4 ends in 89 days")
	m.want("29 days", m.round(60*24*time.Hour), "warning: Support for PHP 7.4 ends in 29 days")
	m.want("the last day", m.round(29*24*time.Hour))
	m.want("over", m.round(24*time.Hour), "support-ended warning: PHP 7.4 isn't supported any more")
	// Allowed for longer, it ends again.
	left(20)
	m.want("a new date", m.round(0), "ends in 20 days")
	w.s.cfg.Notify = notifyConfig{Days: &[]int{}, Ended: new(bool)}
	left(-1)
	m.want("turned off", m.round(48*time.Hour))
}

// Everything there is to tell a team at once is one notification, and what
// comes up on the same day waits for the next.
func TestNoticesTogether(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	m := newMailbox(w)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")), img("ghcr.io/acme/web:2.0", digest("b")))
	w.contents[digest("a")], w.contents[digest("b")] = php("7.4.33"), php("7.3.1")
	w.step()
	got := m.round(0)
	m.want("two versions", got, "2 versions you run aren't supported any more&PHP 7.4&PHP 7.3")
	if link, _ := m.got[0]["link"].(string); link != "" && !strings.Contains(link, "owner=group") {
		t.Errorf("link %q", link)
	}
	w.live[dev] = deployedAs("1", "1.0", img("ghcr.io/acme/web:3.0", digest("c")))
	w.contents[digest("c")] = php("7.2.1")
	w.s.pending.add(&w.s.pending.runs, dev)
	w.step()
	m.want("a few hours later", m.round(3*time.Hour))
	m.want("the next day", m.round(20*time.Hour), "PHP 7.2 isn't supported any more")
}

// What couldn't be sent is sent later, and nothing is lost while no plugin
// sends notifications.
func TestNoticesLater(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	m := newMailbox(w)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.contents[digest("a")] = php("7.4.33")
	w.step()
	m.status = 503
	if err := m.tl.step(t.Context()); err == nil || !m.tl.wait.After(w.now) {
		t.Errorf("%v, waits until %v", err, m.tl.wait)
	}
	send := w.cat.others["cap/"+notifyCapability+"/notifications"]
	delete(w.cat.others, "cap/"+notifyCapability+"/notifications")
	m.want("no such plugin", m.round(time.Hour))
	m.status, w.cat.others["cap/"+notifyCapability+"/notifications"] = 0, send
	m.want("installed", m.round(time.Hour), "PHP 7.4 isn't supported")
}

func TestNotifyConfig(t *testing.T) {
	for raw, want := range map[string]string{
		`{}`:                            "[180 90 30] true",
		`{"notify": {"days": [60, 7]}}`: "[60 7] true",
		`{"notify": {"days": [], "ended": false}}`:        "[] false",
		`{"notify": {"days": [-1]}}`:                      "invalid config: notify.days[0]: 0 to 730 days",
		`{"notify": {"days": [1,2,3,4,5,6,7,8,9,10,11]}}`: "invalid config: notify.days: at most 10",
	} {
		c, err := parseConfig([]byte(raw))
		got := fmt.Sprint(err)
		if err == nil {
			got = fmt.Sprint(*c.Notify.Days, *c.Notify.Ended)
		}
		if got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
	if !slices.IsSortedFunc(defNotifyDays, func(a, b int) int { return b - a }) {
		t.Error("the default days aren't sorted")
	}
}
