package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// The tabs are on git Repositories, drawn with the kit, and shown where
// the viewer can read them: on a configured host, with
// scm.pullrequest.read.
func TestTabs(t *testing.T) {
	g := newRig(t)
	rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, "")
	var ext struct {
		Items []struct {
			ID, Element string
			Kit         bool
			Match       struct{ Kinds, Types []string }
		}
	}
	json.Unmarshal(rec.Body.Bytes(), &ext)
	if rec.Code != http.StatusOK || len(ext.Items) != 3 || ext.Items[0].ID != tabPullRequests || ext.Items[1].Element != "scm-branches" ||
		ext.Items[2].ID != tabEntity || ext.Items[2].Match.Kinds[0] != "component" ||
		!ext.Items[0].Kit || ext.Items[0].Match.Kinds[0] != "repository" || ext.Items[0].Match.Types[0] != "git" {
		t.Fatalf("extensions: %d %s", rec.Code, rec.Body)
	}
	etag := rec.Header().Get("ETag")
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", http.Header{"If-None-Match": {etag}}, ""); rec.Code != http.StatusNotModified {
		t.Errorf("same tag: %d", rec.Code)
	}
	presence := func(who string) string {
		rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+repoRef, who, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("presence as %s: %d %s", who, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if got := presence("alice"); !strings.Contains(got, `"pull-requests":{"present":true}`) || !strings.Contains(got, `"branches":{"present":true}`) {
		t.Errorf("alice: %s", got)
	}
	if got := presence("bob"); !strings.Contains(got, `"pull-requests":{"present":false}`) {
		t.Errorf("bob, without scm.pullrequest.read: %s", got)
	}
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+repoRef, "nobody", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("may not read it: %d", rec.Code)
	}
	// A component kept in the Repository has the tab of its folder's pull
	// requests where its Repository does; one kept in none has none.
	folder := func(who, ref string) string {
		rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+ref, who, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("presence of %s as %s: %d %s", ref, who, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if got := folder("alice", "component:default/pay"); got != `{"items":{"entity-pull-requests":{"present":true}}}`+"\n" {
		t.Errorf("component, alice: %q", got)
	}
	if got := folder("bob", "component:default/pay"); !strings.Contains(got, `"entity-pull-requests":{"present":false}`) {
		t.Errorf("component, bob: %s", got)
	}
	if got := folder("alice", "component:default/alone"); !strings.Contains(got, `"entity-pull-requests":{"present":false}`) {
		t.Errorf("component in no repository: %s", got)
	}
	rec = g.do("GET", "/api/scm/pullrequests?ref="+repoRef+"&path=services/pay&state=all", "alice", http.Header{"X-Forwarded-Prefix": {"/scm"}}, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"number":1`) {
		t.Errorf("a folder's pull requests: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity=nope", "alice", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad entity: %d", rec.Code)
	}
	// The plugin's own API, which the tabs call, answers as scm.v1 does.
	rec = g.do("GET", "/api/scm/pullrequests?ref="+repoRef+"&state=all", "alice", http.Header{"X-Forwarded-Prefix": {"/scm"}}, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"title":"Pay faster"`) {
		t.Errorf("pull requests: %d %s", rec.Code, rec.Body)
	}
	rec = g.do("GET", "/api/scm/branches?ref="+repoRef, "alice", http.Header{"X-Forwarded-Prefix": {"/scm"}}, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"default":true`) {
		t.Errorf("branches: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/api/scm/branches?ref=component:default/x", "alice", http.Header{"X-Forwarded-Prefix": {"/scm"}}, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("not a Repository: %d", rec.Code)
	}
	if rec := g.do("GET", "/scm/assets/tab.js", "", http.Header{"X-Forwarded-Prefix": {"/scm"}}, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "scm-pull-requests") {
		t.Errorf("module: %d", rec.Code)
	}
	// A Repository on no host scm serves has no tabs.
	g.configure(`{"hosts": [{"id": "gl", "type": "gitlab"}]}`)
	if got := presence("alice"); !strings.Contains(got, `"present":false`) {
		t.Errorf("no host: %s", got)
	}
	if rec := g.do("PUT", "/_kigumi/config", "", nil, `{"repositoryTabs": {}}`); rec.Code != http.StatusBadRequest {
		t.Errorf("repositoryTabs without match: %d", rec.Code)
	}
}

// Every operation of the API document reaches core's metrics under its own
// name.
func TestRoutesNamed(t *testing.T) {
	g := newRig(t)
	problems, err := openapiroute.Check(g.s, openapiDoc, "/api/m", http.Header{"Authorization": {"Bearer " + testToken}, "X-Forwarded-Prefix": {"/m"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}
