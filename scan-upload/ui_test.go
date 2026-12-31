package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The menu's item is for those who may upload, and no one else.
func TestUploadItem(t *testing.T) {
	g := newRig(t, nil)
	rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"placement":"menu"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", defaultPrefix+uploadAsset, "", ""); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("the dialog's module: %d", rec.Code)
	}
	for _, c := range []struct {
		who, entity string
		code        int
		want        string
	}{
		{"ci", receipts, 200, `"present":true`},
		{"ci", billing, 200, `"present":false`},
		{"nobody", receipts, 200, `"present":false`},
		{"lister", receipts, 200, `"present":true`},
		{"ci", "repository:default/receipts", 200, `"present":true`},
		{"lister", "repository:default/receipts", 200, `"present":false`}, // code has no SBOM here
		{"ci", "repository:default/receipts-image", 200, `"present":false`},
		{"ci", "component:default/gone", 404, "not_found"},
		{"ci", "not a ref", 400, "bad_entity"},
		{"unsure", receipts, 503, "unavailable"},
	} {
		rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+url.QueryEscape(c.entity), c.who, "")
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s on %s: %d %s", c.who, c.entity, rec.Code, rec.Body)
		}
	}
}

// What was sent is shown to those who may replace it, also when it counts
// no longer, and asking isn't an upload.
func TestSent(t *testing.T) {
	g := newRig(t, nil)
	g.configure(`{"uploadsPerMinute": 1}`)
	get := func(who, query string, code int) (out struct {
		Subject string
		Sent    *struct {
			SentBy, CountsUntil string
			Software            int
			Counts              bool
		}
	}) {
		t.Helper()
		rec := g.do("GET", "/api/scan-upload/sboms?"+query, who, "")
		if rec.Code != code {
			t.Errorf("%s asks %s: %d %s, want %d", who, query, rec.Code, rec.Body, code)
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	of := url.Values{"entity": {receipts}}.Encode()
	if got := get("ci", of, 200); got.Sent != nil || got.Subject != receipts {
		t.Errorf("before: %+v", got)
	}
	g.send("ci", "entity", receipts, spdx("php 8.4.1", "curl 8"), http.StatusCreated, "")
	got := get("ci", of, 200)
	if got.Sent == nil || got.Sent.SentBy != "serviceaccount:default/ci" || got.Sent.Software != 2 || !got.Sent.Counts || got.Sent.CountsUntil != "2027-03-30T12:00:00Z" {
		t.Errorf("sent: %+v", got.Sent)
	}
	g.now = g.now.AddDate(0, 0, 90)
	if got := get("ci", of, 200); got.Sent == nil || got.Sent.Counts {
		t.Errorf("after 90 days: %+v", got.Sent)
	}
	get("nobody", of, 403)
	get("", of, 401)
	get("bad", of, 401)
	get("ci", "", 400)
	get("ci", url.Values{"image": {name + "@" + digest("a")}}.Encode(), 400)
}
