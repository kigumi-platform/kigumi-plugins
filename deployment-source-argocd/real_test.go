package main

import (
	"cmp"
	"os"
	"strings"
	"testing"
	"time"
)

// TestRealArgoCD reads a real Argo CD, which docs/setup.md tells how to set
// up: what the fake one answers is only what we know of it.
func TestRealArgoCD(t *testing.T) {
	url, token := os.Getenv("KIGUMI_TEST_ARGOCD_URL"), os.Getenv("KIGUMI_TEST_ARGOCD_TOKEN_FILE")
	if url == "" || token == "" {
		t.Skip("KIGUMI_TEST_ARGOCD_URL and KIGUMI_TEST_ARGOCD_TOKEN_FILE are not set")
	}
	c, err := newClient(url, token, os.Getenv("KIGUMI_TEST_ARGOCD_CA_FILE"), nil)
	if err != nil {
		t.Fatal(err)
	}
	loaded := make(chan struct{})
	srv := &argoServer{id: "real", client: c, now: time.Now, apps: map[string]map[string]held{}, gone: map[key]time.Time{},
		changed: func(*argoServer, *application) {}, loaded: func(*argoServer) { close(loaded) }}
	go srv.run(t.Context())
	select {
	case <-loaded:
	case <-time.After(30 * time.Second):
		t.Fatal("never loaded: ", srv.down())
	}
	if srv.count() == 0 {
		t.Fatal("it has no applications: make one first")
	}
	srv.mu.RLock()
	defer srv.mu.RUnlock()
	for name, m := range srv.apps {
		for _, a := range m {
			if a.Metadata.UID == "" || a.Metadata.ResourceVersion == "" || a.Spec.Project == "" || a.Status.Sync.Status == "" {
				t.Errorf("%s misses fields: %+v", name, a.Metadata)
			}
			items, current := history(a.application, naming{from: versionImage, names: []string{name}})
			v := deployment{}
			if current != nil {
				v = *current
			}
			t.Logf("%s: %s live, %d deployments, health %s, sync %s, by %s", a.key(), cmp.Or(v.Version, "nothing"), len(items), healthOf(a.application).Status, strings.TrimSpace(syncOf(a.application, naming{from: versionImage}).Status+" "+syncOf(a.application, naming{from: versionImage}).Message), cmp.Or(v.By, "-"))
			if len(a.Status.History) == 0 && a.Status.OperationState != nil && a.Status.OperationState.Phase == "Succeeded" {
				t.Errorf("%s was synced, and has no history", name)
			}
		}
	}
}
