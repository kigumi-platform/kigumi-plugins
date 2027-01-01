package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	password      = "load-pass-1"
	postgresImage = "docker.io/library/postgres:17-alpine"
)

// configYAML is every plugin that needs no tool outside, with a catalog
// closed by default, as permission-rbac's starter policies have it.
const configYAML = `apiVersion: kigumi/v1
server:
  listen: %[1]s
  baseUrl: %[7]s
  dataDir: data-%[8]d
  trustedProxies: [127.0.0.1] # this program gives each person an address of their own
auth:
  users: catalog
database:
  url: %[3]s
  keyFile: secrets/database-key
  adminUrlFile: secrets/database-admin-url
audit:
  instance: replica-%[8]d
  sinks: [{plugin: audit}]
telemetry:
  log: {level: warn}
  metrics: {listen: %[2]s}
permissions:
  required: true
plugins:
  - {name: auth-basic, run: %[4]s/auth-basic/bin/auth-basic, trustRoot: true}
  - name: permission-rbac
    run: %[4]s/permission-rbac/bin/permission-rbac
    trustRoot: true
    requires: [catalog.v1]
    config:
      sources:
        - files: {dir: %[4]s/permission-rbac/examples/policies}
        - files: {dir: %[4]s/permission-rbac/examples/plugins-open}
        - files: {dir: company/policies}
      resourceGrants: {allowedPermissions: [catalog.entity.read]}
  - name: catalog
    run: %[4]s/catalog/bin/catalog
    trustRoot: true
    config:
      extraKindSchemas: [%[4]s/permission-rbac/schemas, %[4]s/notify-webhook/schemas, %[4]s/notifications/schemas, %[4]s/catalog-validation/schemas, %[4]s/scorecards/schemas, %[4]s/catalog-defaults/schemas, %[4]s/end-of-life/schemas, %[4]s/security/schemas]
      globalNamespaces: [kigumi-system]
      entityPage:
        layouts:
          - name: services
            match: {kinds: [component], types: [service]}
            tabs: [catalog/instances, deployments/deployments, catalog/relations, catalog/dependencies, catalog-api-docs/apis, workflows/workflows, workflows/runs]
  - {name: catalog-source-fs, run: %[4]s/catalog-source-fs/bin/catalog-source-fs, config: {path: company/catalog}}
  - {name: catalog-defaults, run: %[4]s/catalog-defaults/bin/catalog-defaults}
  - {name: catalog-validation, run: %[4]s/catalog-validation/bin/catalog-validation, requires: [catalog.v1]}
  - {name: scorecards, run: %[4]s/scorecards/bin/scorecards, requires: [catalog.v1], config: {globalNamespaces: [kigumi-system]}}
  - {name: end-of-life, run: %[4]s/end-of-life/bin/end-of-life, requires: [catalog.v1], config: {globalNamespaces: [kigumi-system], dates: {source: file, file: {path: company/dates.json}}}}
  - {name: security, run: %[4]s/security/bin/security, requires: [catalog.v1], config: {globalNamespaces: [kigumi-system], kev: {source: off}, epss: {source: off}}}
  - {name: catalog-api-docs, run: %[4]s/catalog-api-docs/bin/catalog-api-docs, config: {entityTab: {match: {kinds: [component, system]}}}}
  - {name: api-docs, run: %[4]s/api-docs/bin/api-docs}
  - {name: docs, run: %[4]s/docs/bin/docs, config: {index: {refresh: 10s}}}
  - {name: docs-source-fs, run: %[4]s/docs-source-fs/bin/docs-source-fs, config: {roots: {handbook: {path: company/docs/handbook}}}}
  - {name: notifications, run: %[4]s/notifications/bin/notifications}
  - {name: notify-webhook, run: %[4]s/notify-webhook/bin/notify-webhook, exportEvents: true, assumeServiceAccounts: true}
  - {name: workflows, run: %[4]s/workflows/bin/workflows, assumeServiceAccounts: true, config: {entityTab: {match: {kinds: [component, instance]}}}}
  - {name: deployments, run: %[4]s/deployments/bin/deployments}
  - {name: calendar, run: %[4]s/calendar/bin/calendar}
  - {name: audit, run: %[4]s/audit/bin/audit}
  - {name: ui-shell, run: %[4]s/ui-shell/bin/ui-shell, config: {title: kigumi load test}}
  - {name: load-events, run: %[5]s, config: {control: %[6]s}}
`

// server is kigumi with its database, on this machine, in a folder of its
// own.
type server struct {
	dir, plugins, kigumi  string
	self                  string // this program, which is also the plugin load-events
	base                  string // where people open it: core, or the load balancer
	engine, container     string
	cpus                  string // for kigumi and PostgreSQL, as taskset writes them; "" for all
	replicas              []*replica
	listener              net.Listener // the load balancer's
	unbalance             func()
	once                  sync.Once
	databaseURL, adminURL string
}

// replica is one core with its plugins.
type replica struct {
	address, metrics string
	config, control  string // file names in the server's folder
	cmd              *exec.Cmd
	log              *os.File
	ended            chan struct{}
}

// startDatabase starts PostgreSQL in a container of its own.
func (s *server) startDatabase(ctx context.Context) error {
	for _, e := range []string{"podman", "docker"} {
		if _, err := exec.LookPath(e); err == nil {
			s.engine = e
			break
		}
	}
	if s.engine == "" {
		return errors.New("needs podman or docker, for PostgreSQL")
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	name, pass := fmt.Sprintf("kigumi-load-%d", os.Getpid()), secret()
	args := []string{"run", "-d", "--rm", "--name", name, "-e", "POSTGRES_PASSWORD=" + pass, "-p", "127.0.0.1:" + port + ":5432", "--shm-size", "256m", postgresImage}
	run := func(args ...string) error {
		// podman's container keeps to the CPUs of the command, docker's does not.
		args = s.pinned(append([]string{s.engine}, args...))
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%s: %w: %s", s.engine, err, bytes.TrimSpace(out))
		}
		return err
	}
	// A registry can fail for a moment: that is no result of a load test.
	for _, wait := range []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 0} {
		if run("image", "inspect", postgresImage) == nil {
			break
		}
		err := run("pull", "-q", postgresImage)
		if err == nil {
			break
		}
		if wait == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	if err := run(args...); err != nil {
		return err
	}
	s.container = name
	host := "127.0.0.1:" + port
	s.adminURL = "postgres://postgres:" + pass + "@" + host + "/kigumi?sslmode=disable"
	s.databaseURL = "postgres://" + host + "/kigumi?sslmode=disable"
	// Over TCP: while it sets itself up it listens on its socket alone.
	if err := until(ctx, "PostgreSQL answers", time.Minute, func() error {
		return run("exec", name, "pg_isready", "-h", "127.0.0.1", "-U", "postgres")
	}); err != nil {
		return err
	}
	return run("exec", name, "createdb", "-h", "127.0.0.1", "-U", "postgres", "kigumi")
}

// pinned is a command that keeps to the server's CPUs.
func (s *server) pinned(args []string) []string {
	if s.cpus == "" {
		return args
	}
	return append([]string{"taskset", "-c", s.cpus}, args...)
}

// prepare writes kigumi.yml, its secrets, and people who can sign in.
func (s *server) prepare(ctx context.Context, people []string) error {
	for i, r := range s.replicas {
		port, err := freePort()
		if err != nil {
			return err
		}
		mport, err := freePort()
		if err != nil {
			return err
		}
		r.address, r.metrics = "127.0.0.1:"+port, "127.0.0.1:"+mport
		r.config, r.control = fmt.Sprintf("kigumi-%d.yml", i), fmt.Sprintf("events-%d.sock", i)
	}
	s.base = "http://" + s.replicas[0].address
	if len(s.replicas) > 1 {
		var err error
		if s.listener, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return err
		}
		s.base = "http://" + s.listener.Addr().String()
	}
	if err := os.Mkdir(filepath.Join(s.dir, "secrets"), 0o700); err != nil {
		return err
	}
	files := map[string]string{"secrets/database-key": secret(), "secrets/database-admin-url": s.adminURL}
	for i, r := range s.replicas {
		files[r.config] = fmt.Sprintf(configYAML, r.address, r.metrics, s.databaseURL, s.plugins, s.self, filepath.Join(s.dir, r.control), s.base, i)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o600); err != nil {
			return err
		}
	}
	if err := writeDates(s.plugins, filepath.Join(s.dir, "company", "dates.json")); err != nil {
		return err
	}
	policies := filepath.Join(s.dir, "company", "policies")
	if err := os.MkdirAll(policies, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(policies, "security.yaml"), []byte(problemsPolicy), 0o600); err != nil {
		return err
	}
	setup := exec.CommandContext(ctx, s.kigumi, "db", "setup", "-c", s.replicas[0].config)
	setup.Dir = s.dir
	if out, err := setup.CombinedOutput(); err != nil {
		return fmt.Errorf("kigumi db setup: %w: %s", err, bytes.TrimSpace(out))
	}
	add := func(name string) error {
		cmd := exec.CommandContext(ctx, s.kigumi, "plugin", "exec", "-c", s.replicas[0].config, "auth-basic", "users", "add", name)
		cmd.Dir, cmd.Stdin = s.dir, strings.NewReader(password+"\n"+password+"\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("add %s: %w: %s", name, err, bytes.TrimSpace(out))
		}
		return nil
	}
	// The first makes the tables.
	if err := add(people[0]); err != nil {
		return err
	}
	return each(people[1:], runtime.NumCPU(), add)
}

// start starts every replica. They answer before the catalog is there.
func (s *server) start(ctx context.Context) error {
	for _, r := range s.replicas {
		var err error
		if r.log, err = os.Create(filepath.Join(s.dir, strings.TrimSuffix(r.config, ".yml")+".log")); err != nil {
			return err
		}
		args := s.pinned([]string{s.kigumi, "run", "-c", r.config})
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = s.dir, r.log, r.log
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			return err
		}
		r.cmd, r.ended = cmd, make(chan struct{})
		go func() { _ = cmd.Wait(); close(r.ended) }()
	}
	if s.listener != nil {
		addresses := make([]string, len(s.replicas))
		for i, r := range s.replicas {
			addresses[i] = r.address
		}
		s.unbalance = balance(s.listener, addresses)
	}
	return s.every(ctx, "kigumi answers", time.Minute, func(r *replica) error {
		resp, err := http.Get("http://" + r.address + "/_kigumi/health")
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	})
}

// every waits until f answers nil for each replica, or one ended.
func (s *server) every(ctx context.Context, what string, d time.Duration, f func(*replica) error) error {
	for _, r := range s.replicas {
		if err := until(ctx, what, d, func() error {
			select {
			case <-r.ended:
				return errEnded
			default:
				return f(r)
			}
		}); err != nil {
			return err
		}
	}
	return nil
}

// control is the socket the plugin load-events takes orders on, of the first
// replica: the pages of the others hear of its events too.
func (s *server) control() string { return filepath.Join(s.dir, s.replicas[0].control) }

// pids are the cores': taskset becomes the command it runs.
func (s *server) pids() (out []int) {
	for _, r := range s.replicas {
		out = append(out, r.cmd.Process.Pid)
	}
	return out
}

// catalogComplete waits until every replica's catalog has every entity.
func (s *server) catalogComplete(ctx context.Context, entities float64) error {
	return s.every(ctx, "the whole catalog", 5*time.Minute, func(r *replica) error {
		m, err := scrape("http://"+r.metrics+"/_kigumi/metrics", map[string]string{"catalog_complete": "", "catalog_entities": ""})
		if err != nil {
			return err
		}
		if m["catalog_complete"] != 1 || m["catalog_entities"] < entities {
			return fmt.Errorf("it has %.0f of %.0f entities", m["catalog_entities"], entities)
		}
		return nil
	})
}

// scorecardDone waits until the replica that works them out has a result for
// every entity the company's scorecard is for.
func (s *server) scorecardDone(ctx context.Context, entities float64) error {
	most := 0.0
	return s.every(ctx, "the scorecard's results", 10*time.Minute, func(*replica) error {
		for _, r := range s.replicas {
			m, err := scrape("http://"+r.metrics+"/_kigumi/metrics", map[string]string{"scorecards_results": ""})
			if err != nil {
				return err
			}
			most = max(most, m["scorecards_results"])
		}
		if most < entities {
			return fmt.Errorf("it has %.0f of %.0f", most, entities)
		}
		return nil
	})
}

// softwareKnown waits until end-of-life tells how long the software of this
// many services and databases is supported.
func (s *server) softwareKnown(ctx context.Context, entities float64) error {
	return s.every(ctx, "what runs", 20*time.Minute, func(*replica) error {
		known := 0.0
		for _, r := range s.replicas {
			m, err := scrape("http://"+r.metrics+"/_kigumi/metrics", map[string]string{"end_of_life_entities": "state"})
			if err != nil {
				return err
			}
			for state, n := range m {
				if !strings.HasSuffix(state, " unknown") {
					known += n
				}
			}
		}
		if known < entities {
			return fmt.Errorf("it knows the software of %.0f of %.0f", known, entities)
		}
		return nil
	})
}

// problemsKnown waits until security has worked out what to fix in this many
// services, each with an image of its own.
func (s *server) problemsKnown(ctx context.Context, services float64) error {
	return s.every(ctx, "what to fix first", 20*time.Minute, func(*replica) error {
		scanned, waiting := 0.0, 0.0
		for _, r := range s.replicas {
			m, err := scrape("http://"+r.metrics+"/_kigumi/metrics", map[string]string{"security_images": "scanned", "security_waiting": "what"})
			if err != nil {
				return err
			}
			for what, n := range m {
				switch {
				case what == "security_images true":
					scanned += n
				case strings.HasPrefix(what, "security_waiting "):
					waiting += n
				}
			}
		}
		if scanned < services || waiting > 0 {
			return fmt.Errorf("it has the scans of %.0f of %.0f images, and %.0f wait", scanned, services, waiting)
		}
		return nil
	})
}

var errEnded = errors.New("kigumi ended")

// stop ends kigumi and its database, and leaves nothing running.
func (s *server) stop() {
	s.once.Do(func() {
		if s.unbalance != nil {
			s.unbalance()
		} else if s.listener != nil {
			_ = s.listener.Close()
		}
		var wg sync.WaitGroup
		for _, r := range s.replicas {
			if r.cmd == nil {
				continue
			}
			wg.Go(func() {
				_ = r.cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-r.ended:
				case <-time.After(20 * time.Second):
					_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
					<-r.ended
				}
				r.log.Close()
			})
		}
		wg.Wait()
		if s.container != "" {
			_ = exec.Command(s.engine, "rm", "-f", "-v", s.container).Run()
		}
	})
}

// logTail is the end of each replica's log.
func (s *server) logTail(n int64) string {
	var out strings.Builder
	for _, r := range s.replicas {
		if r.log == nil {
			continue
		}
		f, err := os.Open(r.log.Name())
		if err != nil {
			continue
		}
		if st, err := f.Stat(); err == nil && st.Size() > n {
			_, _ = f.Seek(-n, io.SeekEnd)
		}
		_, _ = io.Copy(&out, f)
		f.Close()
	}
	return out.String()
}

func secret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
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

// until calls f until it answers nil, or errEnded.
func until(ctx context.Context, what string, d time.Duration, f func() error) error {
	for end := time.Now().Add(d); ; {
		err := f()
		if err == nil {
			return nil
		}
		if errors.Is(err, errEnded) || time.Now().After(end) {
			return fmt.Errorf("not in %v: %s: %w", d, what, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// each calls f for every item, some at once, and answers the first error.
func each[T any](items []T, atOnce int, f func(T) error) error {
	var wg sync.WaitGroup
	var first error
	var once sync.Once
	slots := make(chan struct{}, max(atOnce, 1))
	for _, it := range items {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := f(it); err != nil {
				once.Do(func() { first = err })
			}
		})
	}
	wg.Wait()
	return first
}
