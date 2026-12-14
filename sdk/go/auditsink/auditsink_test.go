package auditsink

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type memKeeper struct {
	mu   sync.Mutex
	kept []Batch
	fail error
}

func (k *memKeeper) Keep(_ context.Context, b Batch) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != nil {
		return k.fail
	}
	k.kept = append(k.kept, b)
	return nil
}
func (k *memKeeper) Check(context.Context) error { return k.fail }
func (k *memKeeper) Close() error                { return nil }

func event(instance string, seq int) string {
	return fmt.Sprintf(`{"id":"e%d","time":"2026-01-01T00:00:00Z","type":"core.plugin.restart","outcome":"success","severity":"medium","emitter":{"name":"core","instance":%q,"seq":%d},"hash":"h"}`, seq, instance, seq)
}

func batch(instance string, first, n int) string {
	var evs []string
	for i := range n {
		evs = append(evs, event(instance, first+i))
	}
	return fmt.Sprintf(`{"instance":%q,"first":%d,"last":%d,"events":[%s]}`, instance, first, first+n-1, strings.Join(evs, ","))
}

func post(s *Server, body, caller, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", EventsPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if caller != "" {
		req.Header.Set("X-Kigumi-Caller", caller)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestEvents(t *testing.T) {
	k := &memKeeper{}
	s := NewServer(Plugin{Name: "audit-sink-mem", Version: "0.1.0", Configure: func([]byte) (Keeper, error) { return k, nil }}, "", "tok")
	if rec := post(s, batch("i", 1, 2), "kigumi", "tok"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("before config: %d", rec.Code)
	}
	if err := s.Configure([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if rec := post(s, batch("i", 1, 3), "kigumi", "nope"); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad token: %d", rec.Code)
	}
	if rec := post(s, batch("i", 1, 3), "catalog", "tok"); rec.Code != http.StatusForbidden {
		t.Errorf("not core: %d", rec.Code)
	}
	if rec := post(s, batch("i", 1, 3), "kigumi", "tok"); rec.Code != http.StatusNoContent {
		t.Fatalf("batch: %d %s", rec.Code, rec.Body)
	}
	if len(k.kept) != 1 || k.kept[0].Last != 3 || k.kept[0].Heads()[2].Emitter.Seq != 3 {
		t.Errorf("kept %+v", k.kept)
	}
	for name, body := range map[string]string{
		"gap":           strings.Replace(batch("i", 4, 3), `"seq":5`, `"seq":9`, 1),
		"other":         strings.Replace(batch("i", 4, 2), `"instance":"i","seq":5`, `"instance":"j","seq":5`, 1),
		"count":         strings.Replace(batch("i", 4, 2), `"last":5`, `"last":6`, 1),
		"unknown field": strings.Replace(batch("i", 4, 1), `"first"`, `"x":1,"first"`, 1),
		"instance":      batch("../x", 1, 1),
	} {
		if rec := post(s, body, "kigumi", "tok"); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	k.fail = errors.New("bucket away")
	if rec := post(s, batch("i", 4, 1), "kigumi", "tok"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "bucket away") {
		t.Errorf("failing: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest("GET", "/_kigumi/health", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "NotKeeping") {
		t.Errorf("health while the place is away, ready all the same: %d %s", rec.Code, rec.Body)
	}
}
