package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	devStore    = "secretstore:default/dev-secrets"
	adminsStore = "secretstore:default/admins-secrets"
	openBao     = "http://127.0.0.1:8098"
)

type storeSecret struct{ Key, State, Warning string }

// secretVictims are the plugins the secrets test kills.
var secretVictims = []string{"secret-store-vault", "secrets"}

// secrets checks that each team sees which secrets it has, by name, and that
// losing OpenBao, or either plugin, is told as such and gets well again by
// itself, never as a secret gone missing.
func secrets(alice, bob *user) {
	folder := func(store, path string) string {
		return "/api/secrets/secrets?store=" + q(store) + "&path=" + q(path)
	}
	names := func(u *user, store, path string) []string {
		var page struct {
			Items []struct{ Type, Name string }
		}
		u.getJSON(folder(store, path), &page)
		var out []string
		for _, it := range page.Items {
			out = append(out, it.Type+" "+it.Name)
		}
		return out
	}
	if got := names(bob, devStore, ""); !slices.Equal(got, []string{"folder apps", "folder registries", "folder repos"}) {
		fail(bob, http.MethodGet, folder(devStore, ""), fmt.Sprintf("dev's folders are %v", got))
	}
	if got := names(alice, adminsStore, "repos"); !slices.Equal(got, []string{"secret platform-gitops"}) {
		fail(alice, http.MethodGet, folder(adminsStore, "repos"), fmt.Sprintf("admins' repos are %v", got))
	}
	bob.get(folder(adminsStore, ""), http.StatusForbidden, http.StatusNotFound)

	// The component's tab: its instances' folders, production first.
	const receipts = "/api/secrets/entity?entity=component%3Adefault%2Freceipts"
	var tab struct {
		Groups []struct {
			Ref   string
			Paths []struct{ Path string }
		}
	}
	bob.getJSON(receipts, &tab)
	var paths []string
	for _, g := range tab.Groups {
		for _, p := range g.Paths {
			paths = append(paths, g.Ref+" "+p.Path)
		}
	}
	if want := []string{"instance:default/receipts-prod apps/receipts/production", "instance:default/receipts-dev apps/receipts/development"}; !slices.Equal(paths, want) {
		fail(bob, http.MethodGet, receipts, fmt.Sprintf("the folders are %v, want %v", paths, want))
	}

	const named = "/api/secrets/entity?entity=repository%3Adefault%2F"
	// states are how the secrets a Repository names are, by key.
	states := func(u *user, repo string) map[string]string {
		var ans struct {
			Groups []struct {
				Items []struct{ Secret storeSecret }
			}
		}
		out := map[string]string{}
		if u.getJSON(named+repo, &ans) {
			for _, g := range ans.Groups {
				for _, it := range g.Items {
					out[it.Secret.Key] = strings.TrimSpace(it.Secret.State + " " + it.Secret.Warning)
				}
			}
		}
		return out
	}
	if got := states(alice, "platform-gitops"); got["repos/platform-gitops"] != "found" || got["repos/platform-gitops-deploy"] != "missing" {
		fail(alice, http.MethodGet, named+"platform-gitops", fmt.Sprintf("%v, want the deploy key missing", got))
	}
	const acme = "repos/acme-platform"
	if got := states(bob, "acme-platform"); got[acme] != "found rotationOverdue" {
		fail(bob, http.MethodGet, named+"acme-platform", fmt.Sprintf("%v, want it due for a change", got))
	}

	if runtime.GOOS != "linux" {
		return
	}
	// well waits until dev's folder lists again.
	well := func(after string) {
		probe := *bob
		deadline := time.Now().Add(40 * time.Second)
		for {
			resp, err := probe.c.Get(base + folder(devStore, "registries"))
			if err == nil {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK && strings.Contains(string(b), `"ghcr"`) {
					return
				}
			}
			if time.Now().After(deadline) {
				fail(bob, http.MethodGet, folder(devStore, "registries"), "not well 40s after "+after)
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	signal := func(name string, s syscall.Signal) bool {
		pid := pidOf(name)
		if pid == 0 {
			failed("secrets: no " + name + " process to break")
			return false
		}
		return syscall.Kill(pid, s) == nil
	}

	if !signal("bao", syscall.SIGSTOP) {
		return
	}
	bob.get(folder(devStore, "registries"), http.StatusServiceUnavailable)
	if got := states(bob, "acme-platform")[acme]; got != "unavailable" && !strings.HasPrefix(got, "found") {
		fail(bob, http.MethodGet, named+"acme-platform", "is "+got+" while OpenBao hangs, want what was last known")
	}
	signal("bao", syscall.SIGCONT)
	well("OpenBao hung")

	for _, plugin := range secretVictims {
		if signal(plugin, syscall.SIGKILL) {
			well(plugin + " crashed")
		}
	}
}

// useSecret starts a Workflow whose step reads dev's registry token from
// OpenBao, told only where it is.
func useSecret(u *user) {
	const ref = "component:default/receipts"
	const path = "/api/workflows/workflows/default/publish-receipts/runs"
	var started struct{ ID string }
	b := u.postJSON(path, map[string]any{"id": runID(), "entity": ref, "values": map[string]string{"VERSION": "1.5.0"}}, http.StatusCreated)
	if b == nil || json.Unmarshal(b, &started) != nil || started.ID == "" {
		fail(u, http.MethodPost, path, "no run id")
		return
	}
	deadline := time.Now().Add(time.Minute)
	for {
		var page struct{ Items []run }
		if !u.getJSON("/api/workflows/runs?limit=20&entity="+q(ref), &page) {
			return
		}
		i := slices.IndexFunc(page.Items, func(x run) bool { return strings.HasSuffix(x.ID, "~"+started.ID) })
		if i >= 0 && !slices.Contains([]string{"queued", "waiting", "running"}, page.Items[i].Status) {
			x := page.Items[i]
			var d struct{ Steps []struct{ ID string } }
			if !u.getJSON(runPath(x, "", ref), &d) || len(d.Steps) == 0 {
				return
			}
			log := string(u.get(runPath(x, "/log", ref) + "&step=" + q(d.Steps[0].ID) + "&stream=stdout"))
			if x.Status != "succeeded" || !strings.Contains(log, "with a token of 40 characters") {
				fail(u, http.MethodPost, path, "the run "+x.Status+" and its step logged "+log)
			}
			return
		}
		if time.Now().After(deadline) {
			fail(u, http.MethodPost, path, "the run did not end in a minute")
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// secretValues checks that no value in OpenBao is anywhere kigumi writes:
// its logs, its audit trail and the copies of it, every plugin's data and
// Dagu's own, and the telemetry it sent.
func secretValues(alice *user) {
	var values []string
	for _, p := range []string{"dev/repos/acme-platform", "dev/registries/ghcr", "dev/apps/receipts/production/database", "dev/apps/receipts/development/database", "admins/repos/platform-gitops"} {
		req, _ := http.NewRequest(http.MethodGet, openBao+"/v1/secret/data/teams/"+p, nil)
		req.Header.Set("X-Vault-Token", "demo-root")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			failed("secrets: " + err.Error())
			return
		}
		var ans struct {
			Data struct{ Data map[string]string }
		}
		json.NewDecoder(resp.Body).Decode(&ans)
		resp.Body.Close()
		for _, v := range ans.Data.Data {
			values = append(values, v)
		}
	}
	if len(values) != 8 || slices.ContainsFunc(values, func(v string) bool { return len(v) != 40 }) {
		failed(fmt.Sprintf("secrets: OpenBao has %d values, want 8 of 40 characters", len(values)))
		return
	}
	look := func(where, text string) {
		for _, v := range values {
			if strings.Contains(text, v) {
				failed("secrets: a value from OpenBao is in " + where)
			}
		}
	}
	filepath.WalkDir("../data", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a file gone meanwhile
		}
		if d.IsDir() {
			if d.Name() == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			b, _ := os.ReadFile(path)
			look(path, string(b))
		}
		return nil
	})
	for _, path := range []string{"/spans", "/logs"} {
		if resp, err := http.Get("http://127.0.0.1:4318" + path); err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			look("the telemetry at "+path, string(b))
		}
	}
	look("the metrics", scrape())
	look("the Status page", string(alice.get("/_kigumi/status")))
}
