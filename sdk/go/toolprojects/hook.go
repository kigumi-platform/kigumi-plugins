package toolprojects

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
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

// AuditRefuse is the audit event of webhooks refused.
const AuditRefuse = "security-source.webhook.refuse"

const (
	maxSigned = 1 << 20  // read before its sender is known
	maxHook   = 32 << 20 // from a sender with the secret
)

// Why a webhook is refused; also its audit reason.
var (
	errNoSecret  = errors.New("no_secret")
	errBadSecret = errors.New("bad_secret")
)

// ErrIgnore is a webhook of no interest.
var ErrIgnore = errors.New("of no interest")

// Hook is how the tool's webhook is made. It only tells that a project
// changed: the plugin reads the project itself.
type Hook struct {
	// Signature is the header with the body's HMAC-SHA256 in hex, which can
	// follow "sha256=".
	Signature string
	// Token is the header with the secret itself, for a tool that can't
	// sign. Either one is enough.
	Token string
	// Project is the project the body is about, or ErrIgnore.
	Project func(body []byte) (string, error)
}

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

// carries says whether token is one of keys.
func carries(token string, keys []string) bool {
	got, ok := sha256.Sum256([]byte(token)), false
	for _, k := range keys {
		want := sha256.Sum256([]byte(k))
		ok = subtle.ConstantTimeCompare(got[:], want[:]) == 1 || ok
	}
	return ok && token != ""
}

func signed(signature string, body []byte, keys []string) bool {
	got, err := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	for _, k := range keys {
		m := hmac.New(sha256.New, []byte(k))
		m.Write(body)
		if hmac.Equal(m.Sum(nil), got) {
			return true
		}
	}
	return false
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// Webhook takes the webhook of the server in the path value "tool"
// (security-source.v1's receiveWebhook), and reads the project at once.
func (p *Projects[T]) Webhook(w http.ResponseWriter, r *http.Request) {
	c := p.config.Load()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the plugin is starting; try again")
		return
	}
	id, secret := r.PathValue("tool"), ""
	v := c.servers[id]
	if v != nil {
		secret = v.Secret
	} else {
		id = "unknown" // what a stranger sends names no metric
	}
	keys, hook, most := hookKeys(c.SecretsDir, secret), p.opts.Hook, int64(maxSigned)
	known := hook.Token != "" && carries(r.Header.Get(hook.Token), keys)
	if known {
		most = maxHook
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, most+1))
	switch {
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the body can't be read")
		return
	case int64(len(body)) > most:
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the webhook is too large")
		return
	}
	known = known || hook.Signature != "" && signed(r.Header.Get(hook.Signature), body, keys)
	if !known {
		why := errBadSecret
		if len(keys) == 0 {
			why = errNoSecret
		}
		p.m.webhooks.WithLabelValues(id, why.Error()).Inc()
		p.refused.add(id, strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]), why.Error())
		writeError(w, http.StatusUnauthorized, "bad_secret", "the webhook doesn't have the secret of a server set up here")
		return
	}
	project, err := hook.Project(body)
	if errors.Is(err, ErrIgnore) {
		p.m.webhooks.WithLabelValues(id, "ignored").Inc()
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if err != nil || !p.opts.Tool.Project.MatchString(project) {
		p.m.webhooks.WithLabelValues(id, "bad_request").Inc()
		writeError(w, http.StatusBadRequest, "bad_request", "this isn't a webhook of "+p.opts.Tool.Name)
		return
	}
	p.m.webhooks.WithLabelValues(id, "accepted").Inc()
	v.again(project)
	if len(v.usedBy(project)) > 0 {
		p.publish(events.Event{Type: p.changed(), Subject: id + "/" + project})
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
	if k := (refusal{tool, Clip(address, 64), reason}); f.counts[k] > 0 || len(f.counts) < 10_000 {
		f.counts[k]++
	}
}

func (f *refusals) run(ctx context.Context, rec *audit.Recorder, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.flush(ctx, rec)
		}
	}
}

func (f *refusals) flush(ctx context.Context, rec *audit.Recorder) {
	f.mu.Lock()
	counts := f.counts
	f.counts = nil
	f.mu.Unlock()
	for k, n := range counts {
		rec.Report(ctx, nil, audit.Event{Type: AuditRefuse, Outcome: audit.Denied, Reason: k.reason,
			Data: map[string]any{"tool": k.tool, "address": k.address, "count": n, "reason": k.reason}})
	}
}
