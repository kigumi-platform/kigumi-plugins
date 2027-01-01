package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// The load test is also a plugin, load-events: only a plugin may publish
// events. The test asks it to over a socket in its own folder. It is also the
// company's deploy tool, which scorecards ask about every entity.

const (
	pluginName = "load-events"
	eventType  = "load-events.tick.v1"
)

const manifest = `{
  "apiVersion": "kigumi/v1", "name": "load-events", "version": "0.1.0", "description": "Publishes events for the load test, and has made-up deployments, software and security problems",
  "provides": ["deployment-source.v1", "software-source.v1", "security-source.v1"],
  "configSchema": {"type": "object", "additionalProperties": false, "required": ["control"], "properties": {"control": {"type": "string", "description": "The socket it takes orders on"}}},
  "events": {"publishes": [{"type": "load-events.tick.v1", "description": "Nothing happened", "visibility": "browser"}]}
}`

// publish is what the test asks for: n events for to's pages, at perSecond,
// or as fast as core takes them.
type publish struct {
	N         int      `json:"n"`
	PerSecond int      `json:"perSecond"`
	To        []string `json:"to"`
	Run       string   `json:"run"` // each event's subject starts with it
}

type published struct {
	Accepted int      `json:"accepted"`
	Refused  int      `json:"refused"`
	Why      []string `json:"why,omitempty"`
	Seconds  float64  `json:"seconds"`
}

func servePlugin() error {
	path, ok := strings.CutPrefix(os.Getenv("KIGUMI_LISTEN"), "unix:")
	if !ok {
		return errors.New("load-events listens on the socket core gives it")
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	token := "Bearer " + os.Getenv("KIGUMI_TOKEN")
	return http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != token {
			http.Error(w, "only core can call this plugin", http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /_kigumi/manifest":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = io.WriteString(w, manifest)
		case "PUT /_kigumi/config":
			var in struct{ Control string }
			err := json.NewDecoder(r.Body).Decode(&in)
			if err == nil {
				err = takeOrders(in.Control)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "GET /_kigumi/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status": "ok"}`)
		case "GET /_kigumi/cap/deployment-source.v1/deployments":
			time.Sleep(toolTakes)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(deployments(r.URL.Query().Get("entity"), time.Now()))
		case "POST /_kigumi/cap/software-source.v1/software/query":
			time.Sleep(toolTakes)
			softwareQuery(w, r)
		case "POST /_kigumi/cap/security-source.v1/findings/query":
			time.Sleep(toolTakes)
			problemQuery(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
}

// toolTakes is how long the deploy tool takes to answer about one entity.
const toolTakes = 5 * time.Millisecond

// deployments is deployment-source.v1's answer: every instance was deployed
// in the last 100 days, always the same ones on the same day.
func deployments(ref string, now time.Time) map[string]any {
	ans := map[string]any{"source": map[string]any{"title": "Load test"}, "items": []any{}}
	if strings.HasPrefix(ref, "instance:") {
		at := now.AddDate(0, 0, -hashed(ref)%100).UTC().Format(time.RFC3339)
		image, digest := imageOf(ref)
		d := map[string]any{"id": ref, "version": "1.0.0", "status": "succeeded", "startedAt": at, "finishedAt": at,
			"images": []any{map[string]any{"image": image + ":1.0.0", "digest": digest}}}
		ans["current"], ans["items"] = d, []any{d}
	}
	return ans
}

var ordersOnce sync.Once

// takeOrders listens for what the test asks for, on the socket at path.
func takeOrders(path string) (err error) {
	ordersOnce.Do(func() {
		_ = os.Remove(path) // from a run before a restart
		var ln net.Listener
		if ln, err = net.Listen("unix", path); err != nil {
			return
		}
		go func() {
			_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in publish
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(in.send(r.Context()))
			}))
		}()
	})
	return err
}

// send publishes in batches, ten a second when a rate is asked for.
func (p publish) send(ctx context.Context) published {
	var out published
	began := time.Now()
	batch := 500
	if p.PerSecond > 0 {
		batch = min(batch, max(1, p.PerSecond/10))
	}
	for sent := 0; sent < p.N && ctx.Err() == nil; {
		var evs []map[string]any
		for range min(batch, p.N-sent) {
			evs = append(evs, map[string]any{"type": eventType, "subject": fmt.Sprintf("%s-%d", p.Run, sent), "to": p.To, "time": time.Now().UTC().Format(time.RFC3339Nano)})
			sent++
		}
		if err := post(ctx, evs); err != nil {
			out.Refused += len(evs)
			if len(out.Why) < 3 {
				out.Why = append(out.Why, err.Error())
			}
		} else {
			out.Accepted += len(evs)
		}
		if p.PerSecond > 0 {
			time.Sleep(time.Until(began.Add(time.Duration(float64(sent) / float64(p.PerSecond) * float64(time.Second)))))
		}
	}
	out.Seconds = time.Since(began).Seconds()
	return out
}

func post(ctx context.Context, evs []map[string]any) error {
	b, err := json.Marshal(map[string]any{"events": evs})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, os.Getenv("KIGUMI_CORE")+"/_kigumi/events", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("KIGUMI_TOKEN"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%d %s", resp.StatusCode, bytes.TrimSpace(t))
	}
	return nil
}

// publish has the plugin publish.
func (s *server) publish(ctx context.Context, p publish) (published, error) {
	var out published
	b, _ := json.Marshal(p)
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", s.control())
	}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://load-events/", bytes.NewReader(b))
	if err != nil {
		return out, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
