package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

// SonarQube's webhook tells that an analysis is done, so the project is read
// at once (security-source.v1's receiveWebhook). Only the project's key is
// taken from it.

const (
	hookHeader = "X-Sonar-Webhook-HMAC-SHA256"
	maxHook    = 1 << 20

	auditRefuse = "security-source.webhook.refuse"
)

// Why a webhook is refused; also its audit reason.
var (
	errNoSecret  = errors.New("no_secret")
	errBadSecret = errors.New("bad_secret")
)

// hookKeys are the secrets in the file, the new and the one before.
func hookKeys(dir, file string) []string {
	if file == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && len(out) < 2 {
			out = append(out, l)
		}
	}
	return out
}

func signed(signature string, body []byte, keys []string) error {
	if len(keys) == 0 {
		return errNoSecret
	}
	got, err := hex.DecodeString(signature)
	if err != nil || len(got) != sha256.Size {
		return errBadSecret
	}
	for _, k := range keys {
		m := hmac.New(sha256.New, []byte(k))
		m.Write(body)
		if hmac.Equal(m.Sum(nil), got) {
			return nil
		}
	}
	return errBadSecret
}

func (s *server) handleHook(w http.ResponseWriter, r *http.Request) {
	st := s.settings.Load()
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the plugin is starting; try again")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHook+1))
	switch {
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the body can't be read")
		return
	case len(body) > maxHook:
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the webhook is over 1 MiB")
		return
	}
	id, secret := r.PathValue("tool"), ""
	v := st.servers[id]
	if v != nil {
		secret = v.secret
	} else {
		id = "unknown" // what a stranger sends names no metric
	}
	if err := signed(r.Header.Get(hookHeader), body, hookKeys(st.secretsDir, secret)); err != nil {
		s.m.webhooks.WithLabelValues(id, err.Error()).Inc()
		s.refused.add(id, strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]), err.Error())
		writeError(w, http.StatusUnauthorized, "bad_secret", "the webhook isn't signed with the secret of a server set up here")
		return
	}
	var in struct {
		Project struct {
			Key string `json:"key"`
		} `json:"project"`
		Branch *struct {
			IsMain bool `json:"isMain"`
		} `json:"branch"`
	}
	if json.Unmarshal(body, &in) != nil || !projectRE.MatchString(in.Project.Key) {
		s.m.webhooks.WithLabelValues(id, "bad_request").Inc()
		writeError(w, http.StatusBadRequest, "bad_request", "this isn't a webhook of SonarQube")
		return
	}
	if in.Branch != nil && !in.Branch.IsMain {
		s.m.webhooks.WithLabelValues(id, "ignored").Inc()
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.m.webhooks.WithLabelValues(id, "accepted").Inc()
	v.again(in.Project.Key)
	if len(v.usedBy(in.Project.Key)) > 0 && s.events != nil {
		s.events.Publish(events.Event{Type: s.projectChanged(), Subject: v.id + "/" + in.Project.Key})
	}
	w.WriteHeader(http.StatusAccepted)
}

// refusals counts webhooks refused, by server, address and reason, for one
// audit event of each a minute.
type refusals struct {
	mu     sync.Mutex
	counts map[refusal]int
}

type refusal struct{ tool, address, reason string }

func (f *refusals) add(tool, address, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = map[refusal]int{}
	}
	if k := (refusal{tool, clip(address, 64), reason}); f.counts[k] > 0 || len(f.counts) < 10_000 {
		f.counts[k]++
	}
}

func (f *refusals) run(ctx context.Context, s *server) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.flush(ctx, s)
		}
	}
}

func (f *refusals) flush(ctx context.Context, s *server) {
	f.mu.Lock()
	counts := f.counts
	f.counts = nil
	f.mu.Unlock()
	for k, n := range counts {
		s.audit.Report(ctx, nil, audit.Event{Type: auditRefuse, Outcome: audit.Denied, Reason: k.reason,
			Data: map[string]any{"tool": k.tool, "address": k.address, "count": n, "reason": k.reason}})
	}
}
