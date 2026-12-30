// Command failover runs examples/ha and breaks it, one part after another,
// while someone uses it and the catalog keeps changing: it kills and stops
// replicas of core and of a plugin, restarts PostgreSQL and drops its
// connections. After each it checks that they are still signed in, that no
// request failed longer than the load balancer needs to notice, and that
// every change reached a watcher and an endpoint outside, once, and was
// measured on a scorecard.
//
// It works on a copy of the example and leaves nothing behind. Run it from
// examples/ha, as make failover does, with the bundle image built. COMPOSE
// is the compose command (default: docker compose, else podman compose).
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	password = "failover-pass-1"
	// outside is this machine, as a container reaches it.
	outside = "host.docker.internal"

	// noticed is how long requests may fail after a replica died: the load
	// balancer checks every second, and wants two failures.
	noticed = 5 * time.Second
	// databaseAway is how long they may after PostgreSQL restarts.
	databaseAway = 30 * time.Second
	// delivered is how long a change may take to reach everyone, a job's new
	// replica included: a lease lasts 30 seconds.
	delivered = 90 * time.Second
)

func main() {
	keep := flag.Bool("keep", false, "leave the containers running at the end, to look at them")
	only := flag.String("only", "", "run only the failures whose name contains this")
	flag.Parse()
	t, err := newTest()
	if err == nil {
		err = t.run(*only)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "failover:", err)
		if t != nil {
			t.logs()
		}
	}
	if t != nil && !*keep {
		t.close()
	}
	if err != nil {
		os.Exit(1)
	}
	fmt.Println("failover: ok")
}

type test struct {
	dir, project, base string
	compose            []string
	env                []string
	http               *http.Client

	hook    *endpoint
	visits  *visitor
	watched *watcher
	changes *changer
	rated   map[string]bool // the changes with a result
}

func newTest() (*test, error) {
	compose := strings.Fields(os.Getenv("COMPOSE"))
	if len(compose) == 0 {
		compose = []string{"podman", "compose"}
		if exec.Command("docker", "compose", "version").Run() == nil {
			compose = []string{"docker", "compose"}
		}
	}
	dir, err := os.MkdirTemp("", "kigumi-failover-")
	if err != nil {
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	jar, _ := cookiejar.New(nil)
	t := &test{dir: dir, project: fmt.Sprintf("kigumi-failover-%d", os.Getpid()), compose: compose,
		base:  "http://127.0.0.1:" + port,
		env:   append(os.Environ(), "KIGUMI_PORT="+port, "PODMAN_COMPOSE_WARNING_LOGS=false"),
		http:  &http.Client{Jar: jar, Timeout: 10 * time.Second},
		rated: map[string]bool{}}
	if err := t.prepare(); err != nil {
		return t, err
	}
	return t, nil
}

func freePort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

// prepare copies the example and adds an endpoint outside, and a
// subscription that sends it every change of a component.
func (t *test) prepare() error {
	for _, f := range []string{"compose.yaml", "kigumi.yml", "haproxy.cfg", "postgres-setup.sh", "make-secrets.sh", "catalog"} {
		if out, err := exec.Command("cp", "-R", f, t.dir).CombinedOutput(); err != nil {
			return fmt.Errorf("copy the example: %s", out)
		}
	}
	// The containers' user reads these.
	os.Chmod(t.dir, 0o755)
	if out, err := exec.Command(filepath.Join(t.dir, "make-secrets.sh")).CombinedOutput(); err != nil {
		return fmt.Errorf("make-secrets.sh: %w\n%s", err, out)
	}
	hook, ca, err := newEndpoint()
	if err != nil {
		return err
	}
	t.hook = hook
	secrets := filepath.Join(t.dir, "webhook-secrets", "default", "admins")
	if err := os.MkdirAll(secrets, 0o755); err != nil {
		return err
	}
	for p := secrets; p != t.dir; p = filepath.Dir(p) {
		os.Chmod(p, 0o755)
	}
	if err := write(filepath.Join(secrets, "ca"), string(ca)); err != nil {
		return err
	}
	_, port, _ := net.SplitHostPort(hook.addr)
	at := "https://" + net.JoinHostPort(outside, port) + "/"
	err = write(filepath.Join(t.dir, "catalog", "failover.yaml"), fmt.Sprintf(`apiVersion: kigumi/v1
kind: ServiceAccount
metadata: {name: failover}
spec:
  type: automation
  owner: admins
  memberOf: [admins]
  assumableBy: [notify-webhook]
---
apiVersion: notify.kigumi/v1
kind: OutgoingWebhook
metadata: {name: failover}
spec:
  owner: admins
  url: %sevents
  tls: {caSecret: ca}
---
apiVersion: notify.kigumi/v1
kind: EventSubscription
metadata: {name: failover}
spec:
  owner: admins
  webhook: failover
  serviceAccount: failover
  types: [catalog.entity.changed.v1]
  entities: {kinds: [component]}
---
apiVersion: scorecard.kigumi/v1
kind: Scorecard
metadata: {name: failover, title: Failover}
spec:
  owner: admins
  match: {kinds: [component]}
  scale: {preset: pass}
  checks:
    - {id: owned, title: Has an owner, level: passed, expression: has(entity.spec.owner), message: Set spec.owner.}
`, at))
	if err != nil {
		return err
	}
	// Scorecards, beside each replica of core: one of the two works.
	conf := filepath.Join(t.dir, "kigumi.yml")
	b, err := os.ReadFile(conf)
	if err != nil {
		return err
	}
	const schemas = "        - /usr/lib/kigumi/plugins/notify-webhook/schemas\n"
	if !strings.Contains(string(b), schemas) {
		return errors.New("kigumi.yml no longer lists the schemas as expected")
	}
	if err := write(conf, strings.Replace(string(b), schemas, schemas+"        - /usr/lib/kigumi/plugins/scorecards/schemas\n", 1)+`
  - name: scorecards
    run: /usr/lib/kigumi/plugins/scorecards/scorecards
    requires: [catalog.v1]
`); err != nil {
		return err
	}
	webhook := func(name string) string {
		return fmt.Sprintf("  %s:\n    extra_hosts: [\"%s:host-gateway\"]\n", name, outside)
	}
	core := func(name string) string {
		return fmt.Sprintf("  %s:\n    environment:\n      KIGUMI__PLUGINS__NOTIFY_WEBHOOK__CONFIG__ALLOWED_URLS: '[%q]'\n      KIGUMI__PLUGINS__NOTIFY_WEBHOOK__CONFIG__SENDS_PER_MINUTE: \"6000\"\n      KIGUMI__SERVER__RATE_LIMIT__USER__PER_MINUTE: \"60000\"\n      KIGUMI__SERVER__RATE_LIMIT__USER__BURST: \"10000\"\n", name, at)
	}
	return write(filepath.Join(t.dir, "compose.failover.yaml"), "services:\n"+webhook("notify-webhook-0")+webhook("notify-webhook-1")+core("kigumi-0")+core("kigumi-1"))
}

func write(path, text string) error {
	if err := os.WriteFile(path+".new", []byte(text), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// do runs a compose command.
func (t *test) do(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	args = slices.Concat(t.compose[1:], []string{"-p", t.project, "-f", "compose.yaml", "-f", "compose.failover.yaml"}, args)
	cmd := exec.CommandContext(ctx, t.compose[0], args...)
	cmd.Dir, cmd.Env = t.dir, t.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", t.compose[0], strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

// container is the running or stopped container of a service.
func (t *test) container(service string) (string, error) {
	out, err := exec.Command(t.compose[0], "ps", "-aq", "--filter", "label=com.docker.compose.project="+t.project, "--filter", "label=com.docker.compose.service="+service).Output()
	id := strings.TrimSpace(string(out))
	if err != nil || id == "" || strings.Contains(id, "\n") {
		return "", fmt.Errorf("the container of %s: %q %v", service, id, err)
	}
	return id, nil
}

// engine runs a docker or podman command on a service's container.
func (t *test) engine(service, stdin string, args func(id string) []string) (string, error) {
	id, err := t.container(service)
	if err != nil {
		return "", err
	}
	cmd := exec.Command(t.compose[0], args(id)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %v: %w\n%s", t.compose[0], args(service), err, out)
	}
	return string(out), nil
}

func (t *test) kill(service string) error {
	_, err := t.engine(service, "", func(id string) []string { return []string{"kill", "--signal", "KILL", id} })
	return err
}

func (t *test) stop(service string) error {
	_, err := t.engine(service, "", func(id string) []string { return []string{"stop", "--time", "90", id} })
	return err
}

func (t *test) start(service string) error {
	_, err := t.engine(service, "", func(id string) []string { return []string{"start", id} })
	return err
}

func (t *test) sql(q string) (string, error) {
	out, err := t.engine("postgres", q, func(id string) []string {
		return []string{"exec", "-i", id, "psql", "-U", "postgres", "-d", "kigumi", "-At", "-v", "ON_ERROR_STOP=1"}
	})
	return strings.TrimSpace(out), err
}

func (t *test) logs() {
	for _, s := range []string{"loadbalancer", "kigumi-0", "kigumi-1", "notifications-0", "notifications-1", "notify-webhook-0", "notify-webhook-1", "postgres"} {
		if out, err := t.engine(s, "", func(id string) []string { return []string{"logs", "--tail", "25", id} }); err == nil {
			fmt.Fprintf(os.Stderr, "\n--- %s\n%s", s, out)
		}
	}
}

func (t *test) close() {
	for _, stop := range []func(){t.changes.close, t.visits.close, t.watched.close, t.hook.close} {
		stop()
	}
	if _, err := t.do("down", "-v"); err != nil {
		fmt.Fprintln(os.Stderr, "failover: clean up:", err)
	}
	os.RemoveAll(t.dir)
}

func until(what string, d time.Duration, f func() error) error {
	var err error
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if err = f(); err == nil {
			return nil
		}
	}
	return fmt.Errorf("%s: not after %v: %w", what, d, err)
}

func (t *test) run(only string) error {
	step := func(format string, args ...any) { fmt.Printf("failover: "+format+"\n", args...) }
	step("starting %s", t.base)
	if _, err := t.do("up", "-d"); err != nil {
		return err
	}
	if err := until("core takes traffic", 3*time.Minute, func() error {
		_, err := t.get("/_kigumi/health")
		return err
	}); err != nil {
		return err
	}
	if _, err := t.engine("kigumi-0", password+"\n"+password+"\n", func(id string) []string {
		return []string{"exec", "-i", id, "/usr/local/bin/kigumi", "plugins", "exec", "-c", "/etc/kigumi/kigumi.yml", "auth-basic", "users", "add", "admin", "--groups", "admins"}
	}); err != nil {
		return err
	}
	if err := t.signIn(); err != nil {
		return err
	}
	if err := until("every replica is ready", 2*time.Minute, t.everyReplica); err != nil {
		return err
	}
	step("signed in; every replica is ready")

	t.watched = t.watch()
	t.visits = t.visit()
	t.changes = t.change()
	time.Sleep(3 * time.Second)
	if _, _, err := t.settle(0); err != nil {
		return fmt.Errorf("before any failure: %w", err)
	}

	both := func(f func(string) error, services ...string) func() error {
		return func() error {
			for _, s := range services {
				if err := f(s); err != nil {
					return err
				}
				if err := until("every replica is back", 2*time.Minute, t.everyReplica); err != nil {
					return err
				}
			}
			return nil
		}
	}
	failures := []struct {
		name string
		away time.Duration // how long requests may fail
		do   func() error
	}{
		{"upgrade core, one replica at a time", 0, both(func(s string) error {
			if err := t.stop(s); err != nil {
				return err
			}
			return t.start(s)
		}, "kigumi-0", "kigumi-1")},
		{"kill a replica of core", noticed, both(func(s string) error {
			if err := t.kill(s); err != nil {
				return err
			}
			time.Sleep(5 * time.Second)
			return t.start(s)
		}, "kigumi-0", "kigumi-1")},
		{"kill the replica that sends the webhooks", 0, both(func(s string) error { // one of the two does
			if err := t.kill(s); err != nil {
				return err
			}
			time.Sleep(5 * time.Second)
			return t.start(s)
		}, "notify-webhook-0", "notify-webhook-1")},
		{"drop every database connection", 5 * time.Second, func() error {
			for range 3 {
				if _, err := t.sql("SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE usename LIKE 'kigumi_%'"); err != nil {
					return err
				}
				time.Sleep(3 * time.Second)
			}
			return nil
		}},
		{"restart the database", databaseAway, func() error {
			if err := t.stop("postgres"); err != nil {
				return err
			}
			time.Sleep(10 * time.Second)
			return t.start("postgres")
		}},
	}
	for _, f := range failures {
		if !strings.Contains(f.name, only) {
			continue
		}
		began := time.Now()
		if err := f.do(); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		if err := until("every replica is ready", 2*time.Minute, t.everyReplica); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		away, n, err := t.settle(f.away)
		if err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		step("%s: ok in %v; requests failed for %v at most, %d changes arrived", f.name, time.Since(began).Round(time.Second), away.Round(100*time.Millisecond), n)
	}
	return nil
}

func (t *test) get(path string) ([]byte, error) {
	resp, err := t.http.Get(t.base + path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%s: %d %.200s", path, resp.StatusCode, b)
	}
	return b, err
}

var (
	loginForm  = regexp.MustCompile(`<form[^>]*action="([^"]*)"`)
	loginField = regexp.MustCompile(`name="login" value="([^"]*)"`)
)

// signIn signs in as a browser does, over whichever replicas answer.
func (t *test) signIn() error {
	resp, err := t.http.Get(t.base + "/_kigumi/login?provider=auth-basic&next=/home/")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	page, _ := io.ReadAll(resp.Body)
	form, field := loginForm.FindSubmatch(page), loginField.FindSubmatch(page)
	if field == nil {
		return fmt.Errorf("no sign-in form at %s: %d %.300s", resp.Request.URL, resp.StatusCode, page)
	}
	to := resp.Request.URL
	if form != nil {
		if to, err = to.Parse(strings.ReplaceAll(string(form[1]), "&amp;", "&")); err != nil {
			return err
		}
	}
	in, err := t.http.PostForm(to.String(), url.Values{"username": {"admin"}, "password": {password}, "login": {string(field[1])}})
	if err != nil {
		return err
	}
	in.Body.Close()
	if b, err := t.get("/_kigumi/me"); err != nil || !bytes.Contains(b, []byte("user:default/admin")) {
		return fmt.Errorf("not signed in: %s %v", b, err)
	}
	return nil
}

// everyReplica reads the status, which has every replica of core and of
// each plugin.
func (t *test) everyReplica() error {
	b, err := t.get("/_kigumi/status")
	if err != nil {
		return err
	}
	type replica struct{ Name, State string }
	var st struct {
		Core struct {
			Replicas   []replica
			Conditions []struct{ Type, Status, Severity, Reason, Message string }
		}
		Items []struct {
			Name, Status string
			Replicas     []replica
		}
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return err
	}
	ready := func(rs []replica) bool {
		return !slices.ContainsFunc(rs, func(r replica) bool { return r.State != "ready" })
	}
	if len(st.Core.Replicas) != 2 || !ready(st.Core.Replicas) {
		return fmt.Errorf("core: %+v", st.Core.Replicas)
	}
	for _, c := range st.Core.Conditions {
		if c.Status == "False" && c.Severity != "Info" {
			return fmt.Errorf("core: %+v", c)
		}
	}
	for _, p := range st.Items {
		if p.Status != "ready" || len(p.Replicas) != 0 && !ready(p.Replicas) {
			return fmt.Errorf("%s: %s %+v", p.Name, p.Status, p.Replicas)
		}
		if strings.HasPrefix(p.Name, "notif") && len(p.Replicas) < 2 {
			return fmt.Errorf("%s has not two replicas: %+v", p.Name, p.Replicas)
		}
	}
	return nil
}

// settle waits for every change so far to arrive everywhere, and checks how
// long requests failed since the last settle.
func (t *test) settle(may time.Duration) (away time.Duration, n int, err error) {
	names := t.changes.sofar()
	missing := func(have map[string]int) (out []string) {
		for _, n := range names {
			if have[n] == 0 {
				out = append(out, n)
			}
		}
		return out
	}
	err = until("every change arrives", delivered, func() error {
		w, h := missing(t.watched.heard()), missing(t.hook.got())
		if len(w)+len(h) > 0 {
			return fmt.Errorf("of %d changes the watcher misses %v, the endpoint %v", len(names), w, h)
		}
		return t.measured(names)
	})
	if err != nil {
		return 0, 0, err
	}
	time.Sleep(2 * time.Second) // for one that comes twice
	for n, times := range t.watched.heard() {
		if times > 1 {
			return 0, 0, fmt.Errorf("the watcher heard of %s %d times", n, times)
		}
	}
	for n, times := range t.hook.got() {
		if times > 1 {
			return 0, 0, fmt.Errorf("the endpoint got %s %d times, as other messages", n, times)
		}
	}
	away, last, signedOut := t.visits.since()
	switch {
	case signedOut != "":
		return 0, 0, fmt.Errorf("signed out: %s", signedOut)
	case away > may:
		return 0, 0, fmt.Errorf("requests failed for %v, want at most %v; the last: %s", away.Round(time.Millisecond), may, last)
	}
	return away, len(names), nil
}

// measured checks that each of names has a result on the scorecard.
func (t *test) measured(names []string) error {
	for _, n := range names {
		if t.rated[n] {
			continue
		}
		b, err := t.get("/api/_cap/scorecard.v1/entities/component/default/" + n + "/results")
		if err != nil {
			return err
		}
		if !bytes.Contains(b, []byte(`"level":"passed"`)) {
			return fmt.Errorf("%s was not measured on the scorecard: %.200s", n, b)
		}
		t.rated[n] = true
	}
	// Pages that show them were told.
	b, err := t.get("/_kigumi/events?all=true&types=scorecard.result.changed.v1&limit=1")
	if err == nil && !bytes.Contains(b, []byte(`"source":"scorecards"`)) {
		err = fmt.Errorf("no scorecard.result.changed.v1: %.200s", b)
	}
	return err
}

// visitor is someone who keeps opening pages.
type visitor struct {
	stop      context.CancelFunc
	done      sync.WaitGroup
	mu        sync.Mutex
	failing   map[string]time.Time // since when, by path
	longest   time.Duration
	last      string
	signedOut string
}

func (t *test) visit() *visitor {
	ctx, stop := context.WithCancel(context.Background())
	v := &visitor{stop: stop, failing: map[string]time.Time{}}
	for _, path := range []string{"/_kigumi/me", "/catalog/", "/api/_cap/catalog.v1/entities?limit=5", "/api/_cap/inbox.v1/inbox?limit=5"} {
		v.done.Go(func() {
			for ctx.Err() == nil {
				began := time.Now()
				req, _ := http.NewRequestWithContext(ctx, "GET", t.base+path, nil)
				resp, err := t.http.Do(req)
				status, body := 0, ""
				if err == nil {
					b, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					status, body = resp.StatusCode, fmt.Sprintf("%.300s", b)
				}
				if ctx.Err() != nil {
					return
				}
				v.saw(path, began, status, body, err)
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
	return v
}

func (v *visitor) saw(path string, began time.Time, status int, body string, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if status == http.StatusOK {
		if since, ok := v.failing[path]; ok {
			v.longest = max(v.longest, time.Since(since))
			delete(v.failing, path)
		}
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		v.signedOut = fmt.Sprintf("%s: %d %s", path, status, body)
	}
	if _, ok := v.failing[path]; !ok {
		v.failing[path] = began
	}
	v.last = fmt.Sprintf("%s: %d %s %v", path, status, body, err)
}

// since is the longest a page failed since the last call.
func (v *visitor) since() (away time.Duration, last, signedOut string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	away, last, signedOut = v.longest, v.last, v.signedOut
	for _, since := range v.failing {
		away = max(away, time.Since(since))
	}
	v.longest, v.last = 0, ""
	return away, last, signedOut
}

func (v *visitor) close() {
	if v != nil {
		v.stop()
		v.done.Wait()
	}
}

// changer adds a component to the catalog every half second.
type changer struct {
	stop context.CancelFunc
	done sync.WaitGroup
	mu   sync.Mutex
	all  []string
}

func (t *test) change() *changer {
	ctx, stop := context.WithCancel(context.Background())
	c := &changer{stop: stop}
	c.done.Go(func() {
		for n := 1; ctx.Err() == nil; n++ {
			name := fmt.Sprintf("change-%d", n)
			if err := write(filepath.Join(t.dir, "catalog", name+".yaml"), fmt.Sprintf("apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: %s}\nspec: {type: service, lifecycle: production, owner: admins}\n", name)); err == nil {
				c.mu.Lock()
				c.all = append(c.all, name)
				c.mu.Unlock()
			}
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	})
	return c
}

func (c *changer) sofar() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.all)
}

func (c *changer) close() {
	if c != nil {
		c.stop()
		c.done.Wait()
	}
}

// tally counts the messages about each component; the same one again, by its
// id, counts once.
type tally struct {
	mu   sync.Mutex
	seen map[string]bool
	n    map[string]int
}

func newTally() tally { return tally{seen: map[string]bool{}, n: map[string]int{}} }

func (c *tally) add(id, subject string) {
	name, ok := strings.CutPrefix(subject, "component:default/change-")
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok && !c.seen[id] {
		c.seen[id] = true
		c.n["change-"+name]++
	}
}

func (c *tally) counts() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]int{}
	for k, v := range c.n {
		out[k] = v
	}
	return out
}

type event struct{ ID, Type, Subject string }

// watcher follows the event stream as a browser does: it goes on, at any
// replica, after the last event it had.
type watcher struct {
	stop context.CancelFunc
	done sync.WaitGroup
	tally
}

func (t *test) watch() *watcher {
	ctx, stop := context.WithCancel(context.Background())
	w := &watcher{stop: stop, tally: newTally()}
	hc := &http.Client{Jar: t.http.Jar}
	last := ""
	once := func() {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", t.base+"/_kigumi/events?watch=true&all=true&types=catalog.entity.changed.v1", nil)
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return
		}
		quiet := time.AfterFunc(40*time.Second, cancel) // a beat comes every 25
		defer quiet.Stop()
		for s := bufio.NewScanner(resp.Body); s.Scan(); {
			quiet.Reset(40 * time.Second)
			if id, ok := strings.CutPrefix(s.Text(), "id: "); ok {
				last = id
			}
			if data, ok := strings.CutPrefix(s.Text(), "data: "); ok {
				var e event
				if json.Unmarshal([]byte(data), &e) == nil && e.Type != "" {
					w.add(e.ID, e.Subject)
				}
			}
		}
	}
	w.done.Go(func() {
		for ctx.Err() == nil {
			once()
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	})
	return w
}

func (w *watcher) heard() map[string]int { return w.counts() }

func (w *watcher) close() {
	if w != nil {
		w.stop()
		w.done.Wait()
	}
}

// endpoint receives the subscription's webhooks.
type endpoint struct {
	addr string
	srv  *http.Server
	tally
}

func newEndpoint() (*endpoint, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "failover"}, DNSNames: []string{outside},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	l, err := net.Listen("tcp", ":0") // containers reach it over the machine's address
	if err != nil {
		return nil, nil, err
	}
	e := &endpoint{addr: l.Addr().String(), tally: newTally()}
	e.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var ev event
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&ev); err != nil {
				http.Error(w, "not an event", http.StatusBadRequest)
				return
			}
			e.add(r.Header.Get("webhook-id"), ev.Subject)
		})}
	go e.srv.ServeTLS(l, "", "")
	return e, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

func (e *endpoint) got() map[string]int { return e.counts() }

func (e *endpoint) close() {
	if e != nil {
		e.srv.Close()
	}
}
