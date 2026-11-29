package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// clock is a time the tests move, read by the sync loop too.
type clock struct{ t atomic.Pointer[time.Time] }

func (c *clock) now() time.Time  { return *c.t.Load() }
func (c *clock) set(t time.Time) { c.t.Store(&t) }

var t0 = time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)

// newTestServer answers a server whose loop syncs once when configured and
// then only when a test calls syncDue.
func newTestServer(t *testing.T, dir string) (*server, *clock) {
	t.Helper()
	c := &clock{}
	c.set(t0)
	s := newServer(testToken, dir, c.now)
	s.newTicker = func(time.Duration) (<-chan time.Time, func()) { return nil, func() {} }
	t.Cleanup(s.Close)
	return s, c
}

func call(s http.Handler, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

// configure pushes cfg as core does and waits for the first sync.
func configure(t *testing.T, s *server, cfg string) {
	t.Helper()
	before := s.rounds.Load()
	if rec := call(s, "PUT", "/_kigumi/config", cfg); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.rounds.Load() == before || call(s, "GET", "/_kigumi/health", "").Code != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("never read every feed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type docList struct {
	Items []struct {
		Location   string `json:"location"`
		Precedence string `json:"precedence"`
		UpdatedAt  string `json:"updatedAt"`
		Document   struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name        string            `json:"name"`
				Namespace   string            `json:"namespace"`
				Title       string            `json:"title"`
				Description string            `json:"description"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Owner    string   `json:"owner"`
				Timezone string   `json:"timezone"`
				Type     string   `json:"type"`
				Periods  []period `json:"periods"`
			} `json:"spec"`
		} `json:"document"`
	} `json:"items"`
	Problems []problem `json:"problems"`
}

func docs(t *testing.T, s *server) docList {
	t.Helper()
	rec := call(s, "GET", documentsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("documents: %d %s", rec.Code, rec.Body)
	}
	var l docList
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

const holidays = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nX-WR-CALNAME:Japan holidays\r\nX-WR-CALDESC:Public holidays in Japan\r\n" +
	"BEGIN:VEVENT\r\nUID:a\r\nSUMMARY:Labour Thanksgiving Day\r\nDTSTART;VALUE=DATE:20261123\r\nDTEND;VALUE=DATE:20261124\r\nEND:VEVENT\r\n" +
	"BEGIN:VEVENT\r\nUID:b\r\nSUMMARY:Long ago\r\nDTSTART;VALUE=DATE:20200101\r\nEND:VEVENT\r\n" +
	"END:VCALENDAR\r\n"

// feedServer serves body at /cal.ics with an ETag, answering status when
// set, and counts requests and conditional ones.
type feedServer struct {
	*httptest.Server
	mu          sync.Mutex
	body        string
	status      int
	noETag      bool
	requests    int
	conditional int
}

func newFeedServer(t *testing.T, body string) *feedServer {
	f := &feedServer{body: body}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		if f.status != 0 {
			http.Error(w, "nope at "+r.URL.Path, f.status)
			return
		}
		etag := fmt.Sprintf(`"%d"`, len(f.body))
		if f.noETag {
			etag = ""
		}
		if etag != "" && r.Header.Get("If-None-Match") == etag {
			f.conditional++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "text/calendar")
		io.WriteString(w, f.body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *feedServer) set(body string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.body, f.status = body, status
}

func (f *feedServer) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, f.conditional
}

func feedConfigJSON(name, extra string) string {
	return `{"name":"` + name + `","owner":"platform","timezone":"Asia/Tokyo"` + extra + `}`
}

func TestDocuments(t *testing.T) {
	f := newFeedServer(t, holidays)
	s, _ := newTestServer(t, t.TempDir())
	if rec := call(s, "GET", documentsPath, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("unconfigured: %d", rec.Code)
	}
	configure(t, s, `{"feeds":[`+feedConfigJSON("jp-holidays", `,"type":"holidays","url":"`+f.URL+`/cal.ics"`)+`,`+
		feedConfigJSON("ops-holidays", `,"namespace":"ops","title":"Ops days","description":"Ours","url":"`+f.URL+`/cal.ics"`)+`]}`)
	l := docs(t, s)
	if len(l.Items) != 2 || len(l.Problems) != 0 {
		t.Fatalf("%+v", l)
	}
	jp, ops := l.Items[0], l.Items[1]
	switch {
	case jp.Location != "feeds/jp-holidays" || jp.Precedence != "synced" || jp.UpdatedAt != t0.Format(time.RFC3339):
		t.Errorf("document %+v", jp)
	case jp.Document.Kind != "Schedule" || jp.Document.Metadata.Name != "jp-holidays" || jp.Document.Metadata.Annotations[managedByKey] != "ical":
		t.Errorf("entity %+v", jp.Document)
	case jp.Document.Metadata.Title != "Japan holidays" || jp.Document.Metadata.Description != "Public holidays in Japan":
		t.Errorf("the calendar's own name and description: %+v", jp.Document.Metadata)
	case jp.Document.Spec.Owner != "platform" || jp.Document.Spec.Timezone != "Asia/Tokyo" || jp.Document.Spec.Type != "holidays":
		t.Errorf("spec %+v", jp.Document.Spec)
	case len(jp.Document.Spec.Periods) != 1 || jp.Document.Spec.Periods[0] != (period{Start: "2026-11-23", Title: "Labour Thanksgiving Day"}):
		t.Errorf("periods, in the window only: %+v", jp.Document.Spec.Periods)
	case ops.Location != "feeds/ops/ops-holidays" || ops.Document.Metadata.Namespace != "ops" || ops.Document.Metadata.Title != "Ops days" || ops.Document.Metadata.Description != "Ours" || ops.Document.Spec.Type != "":
		t.Errorf("ops %+v", ops)
	}
	// The catalog reads each with the Schedule engine.
	var raw struct {
		Items []struct {
			Document struct {
				Spec map[string]any `json:"spec"`
			} `json:"document"`
		} `json:"items"`
	}
	json.Unmarshal(call(s, "GET", documentsPath, "").Body.Bytes(), &raw)
	for _, it := range raw.Items {
		if sch, err := schedule.Parse(it.Document.Spec); err != nil || !sch.Active(time.Date(2026, 11, 23, 12, 0, 0, 0, tokyo)) {
			t.Errorf("not a schedule active on the holiday: %v", err)
		}
	}
	// The ETag is the answer's.
	rec := call(s, "GET", documentsPath, "")
	if again := call(s, "GET", documentsPath, "", "If-None-Match", rec.Header().Get("ETag")); again.Code != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", again.Code)
	}
}

func TestFetchAgain(t *testing.T) {
	f := newFeedServer(t, holidays)
	dir := t.TempDir()
	s, c := newTestServer(t, dir)
	configure(t, s, `{"interval":"1h","feeds":[`+feedConfigJSON("jp", `,"url":"`+f.URL+`/cal.ics"`)+`]}`)
	// Not due before interval; then a conditional fetch that keeps it.
	c.set(t0.Add(59 * time.Minute))
	s.syncDue(t.Context())
	if n, _ := f.counts(); n != 1 {
		t.Errorf("fetched %d times before the interval", n)
	}
	c.set(t0.Add(time.Hour))
	s.syncDue(t.Context())
	if n, cond := f.counts(); n != 2 || cond != 1 {
		t.Errorf("%d fetches, %d conditional", n, cond)
	}
	if l := docs(t, s); l.Items[0].UpdatedAt != t0.Format(time.RFC3339) || len(l.Problems) != 0 {
		t.Errorf("not modified changed it: %+v", l)
	}
	// Nor does the same calendar again from a server without ETags.
	f.mu.Lock()
	f.noETag = true
	f.mu.Unlock()
	c.set(t0.Add(2 * time.Hour))
	s.syncDue(t.Context())
	if n, _ := f.counts(); n != 3 {
		t.Errorf("%d fetches", n)
	}
	if l := docs(t, s); l.Items[0].UpdatedAt != t0.Format(time.RFC3339) || len(l.Problems) != 0 {
		t.Errorf("the same again changed it: %+v", l)
	}
	// A change is taken, with when.
	f.set(strings.Replace(holidays, "Labour", "Labor", 1), 0)
	c.set(t0.Add(3 * time.Hour))
	s.syncDue(t.Context())
	l := docs(t, s)
	if l.Items[0].Document.Spec.Periods[0].Title != "Labor Thanksgiving Day" || l.Items[0].UpdatedAt != t0.Add(3*time.Hour).Format(time.RFC3339) {
		t.Errorf("after a change: %+v", l.Items[0])
	}
	// A failure keeps the last copy, shows a problem without the URL, and
	// is retried after a minute, doubling, up to interval.
	f.set("", http.StatusInternalServerError)
	at := t0.Add(4 * time.Hour)
	c.set(at)
	s.syncDue(t.Context())
	l = docs(t, s)
	if len(l.Items) != 1 || len(l.Problems) != 1 || !strings.Contains(l.Problems[0].Message, "500 Internal Server Error") ||
		strings.Contains(l.Problems[0].Message, f.URL) || l.Problems[0].Location != "feeds/jp" {
		t.Errorf("after a failure: %+v", l)
	}
	for i, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		n, _ := f.counts()
		c.set(at.Add(wait - time.Second))
		s.syncDue(t.Context())
		if m, _ := f.counts(); m != n {
			t.Errorf("retry %d: asked again before %v", i, wait)
		}
		at = at.Add(wait)
		c.set(at)
		s.syncDue(t.Context())
		if m, _ := f.counts(); m != n+1 {
			t.Errorf("retry %d: not asked again after %v", i, wait)
		}
	}
	for range 10 {
		at = at.Add(time.Hour)
		c.set(at)
		s.syncDue(t.Context())
	}
	n, _ := f.counts()
	c.set(at.Add(59 * time.Minute))
	s.syncDue(t.Context())
	if m, _ := f.counts(); m != n {
		t.Error("retries go past interval")
	}
	// Back again, the problem goes.
	f.set(holidays, 0)
	c.set(at.Add(time.Hour))
	s.syncDue(t.Context())
	if l := docs(t, s); len(l.Problems) != 0 {
		t.Errorf("after recovering: %+v", l.Problems)
	}
	// The copy is the user's own.
	if st, err := os.Stat(filepath.Join(dir, "feeds", "jp.json")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("copy: %v %v", st, err)
	}
}

func TestRestartServesTheLastCopy(t *testing.T) {
	f := newFeedServer(t, holidays)
	dir := t.TempDir()
	s, _ := newTestServer(t, dir)
	cfg := `{"feeds":[` + feedConfigJSON("jp", `,"namespace":"ops","url":"`+f.URL+`/cal.ics"`) + `]}`
	configure(t, s, cfg)
	s.Close()
	// The feed is down after a restart: the copy is served, with a problem.
	f.set("", http.StatusBadGateway)
	s2, _ := newTestServer(t, dir)
	configure(t, s2, cfg)
	if l := docs(t, s2); len(l.Items) != 1 || len(l.Items[0].Document.Spec.Periods) != 1 || len(l.Problems) != 1 {
		t.Errorf("after a restart: %+v", l)
	}
	// A copy of another address is not.
	s3, _ := newTestServer(t, dir)
	configure(t, s3, strings.Replace(cfg, "/cal.ics", "/other.ics", 1))
	if l := docs(t, s3); len(l.Items) != 0 || len(l.Problems) != 1 {
		t.Errorf("another address: %+v", l)
	}
	// Nor one that is not a copy.
	os.WriteFile(filepath.Join(dir, "feeds", "ops.jp.json"), []byte("{"), 0o600)
	s4, _ := newTestServer(t, dir)
	configure(t, s4, cfg)
	if l := docs(t, s4); len(l.Items) != 0 {
		t.Errorf("a broken copy: %+v", l)
	}
}

// TestNotReadYet checks that the source answers 503 until every feed has
// been read or tried, so the catalog is not complete without them.
func TestNotReadYet(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		io.WriteString(w, holidays)
	}))
	defer slow.Close()
	defer close(release)
	f := newFeedServer(t, holidays)
	s, _ := newTestServer(t, t.TempDir())
	if rec := call(s, "PUT", "/_kigumi/config", `{"feeds":[`+feedConfigJSON("a", `,"url":"`+f.URL+`"`)+`,`+feedConfigJSON("b", `,"url":"`+slow.URL+`"`)+`]}`); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	time.Sleep(50 * time.Millisecond)
	if rec := call(s, "GET", documentsPath, ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "source_unavailable") {
		t.Errorf("documents: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"status":"Fetching 1 of 2 calendar feeds for the first time"`) {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	// With a copy from an earlier run, the slow feed counts as read.
	dir := t.TempDir()
	fb := feedConfig{Name: "b", URL: slow.URL}
	writeFileAtomic(filepath.Join(dir, "feeds", "b.json"), savedFeed{Source: source(&fb), ICS: holidays, ChangedAt: t0})
	s2, _ := newTestServer(t, dir)
	call(s2, "PUT", "/_kigumi/config", `{"feeds":[`+feedConfigJSON("b", `,"url":"`+slow.URL+`"`)+`]}`)
	if l := docs(t, s2); len(l.Items) != 1 {
		t.Errorf("with a copy: %+v", l)
	}
}

func TestTooLarge(t *testing.T) {
	f := newFeedServer(t, holidays+strings.Repeat("X", maxFeedBytes))
	s, _ := newTestServer(t, t.TempDir())
	configure(t, s, `{"feeds":[`+feedConfigJSON("big", `,"url":"`+f.URL+`"`)+`]}`)
	if l := docs(t, s); len(l.Items) != 0 || len(l.Problems) != 1 || !strings.Contains(l.Problems[0].Message, "larger than 16 MiB") {
		t.Errorf("%+v", l)
	}
}

func TestSecretURL(t *testing.T) {
	f := newFeedServer(t, holidays)
	dir := t.TempDir()
	secret := filepath.Join(dir, "url")
	os.WriteFile(secret, []byte(f.URL+"/private-a1b2c3/basic.ics\n"), 0o600)
	s, c := newTestServer(t, filepath.Join(dir, "data"))
	configure(t, s, `{"feeds":[`+feedConfigJSON("jp", `,"urlFile":"`+secret+`"`)+`]}`)
	if l := docs(t, s); len(l.Items) != 1 || len(l.Problems) != 0 {
		t.Fatalf("%+v", l)
	}
	if h := call(s, "GET", "/_kigumi/health", ""); h.Code != http.StatusOK || !strings.Contains(h.Body.String(), `"type":"FeedsFetched","status":"True"`) {
		t.Errorf("fetched: %d %s", h.Code, h.Body)
	}
	// Errors never show the address, from the file or the server.
	f.set("", http.StatusNotFound)
	c.set(t0.Add(time.Hour))
	s.syncDue(t.Context())
	body := call(s, "GET", documentsPath, "").Body.String()
	if strings.Contains(body, "a1b2c3") || !strings.Contains(body, "404") {
		t.Errorf("problem shows the secret, or not the failure: %s", body)
	}
	// Health says so too, still ready on the copy it has.
	h := call(s, "GET", "/_kigumi/health", "")
	if hb := h.Body.String(); h.Code != http.StatusOK || strings.Contains(hb, "a1b2c3") || !strings.Contains(hb, `"reason":"FetchFailed","message":"1 of 1 calendar feeds failed to fetch: `) || !strings.Contains(hb, "404") {
		t.Errorf("health shows the secret, or not the failure: %d %s", h.Code, hb)
	}
	f.Close()
	c.set(t0.Add(3 * time.Hour))
	s.syncDue(t.Context())
	if body := call(s, "GET", documentsPath, "").Body.String(); strings.Contains(body, "a1b2c3") || strings.Contains(body, "127.0.0.1") && strings.Contains(body, "/private") {
		t.Errorf("unreachable: %s", body)
	}
	os.Remove(secret)
	c.set(t0.Add(5 * time.Hour))
	s.syncDue(t.Context())
	if body := call(s, "GET", documentsPath, "").Body.String(); !strings.Contains(body, "cannot read urlFile") {
		t.Errorf("no file: %s", body)
	}
}

// fakeCalDAV answers calendar-query REPORTs on /dav/ops/ with ics as one
// object, for the user alice/secret or the token tok.
func fakeCalDAV(t *testing.T, ics string) (*httptest.Server, *[]string) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pw, basic := r.BasicAuth()
		if !(basic && user == "alice" && pw == "secret") && r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Method != "REPORT" || r.URL.Path != "/dav/ops/" || r.Header.Get("Depth") != "1" {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			return
		}
		queries = append(queries, string(body))
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		var data strings.Builder
		xmlEscape(&data, ics)
		fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
<d:response><d:href>/dav/ops/a.ics</d:href><d:propstat><d:prop><d:getetag>"1"</d:getetag><c:calendar-data>%s</c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`, data.String())
	}))
	t.Cleanup(srv.Close)
	return srv, &queries
}

func xmlEscape(b *strings.Builder, s string) {
	strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").WriteString(b, s)
}

func TestCalDAV(t *testing.T) {
	srv, queries := fakeCalDAV(t, holidays)
	dir := t.TempDir()
	pw, tok := filepath.Join(dir, "pw"), filepath.Join(dir, "tok")
	os.WriteFile(pw, []byte("secret\n"), 0o600)
	os.WriteFile(tok, []byte("tok"), 0o600)
	for _, auth := range []string{`"username":"alice","passwordFile":"` + pw + `"`, `"tokenFile":"` + tok + `"`} {
		s, _ := newTestServer(t, filepath.Join(dir, "data"))
		configure(t, s, `{"feeds":[`+feedConfigJSON("ops", `,"caldav":{"url":"`+srv.URL+`/dav/ops/",`+auth+`}`)+`]}`)
		l := docs(t, s)
		if len(l.Items) != 1 || len(l.Problems) != 0 || l.Items[0].Document.Metadata.Title != "Japan holidays" || len(l.Items[0].Document.Spec.Periods) != 1 {
			t.Errorf("%s: %+v", auth, l)
		}
		// The query asks for events in the window, in UTC.
		q := (*queries)[len(*queries)-1]
		if !strings.Contains(q, `start="20261017T000000Z"`) && !strings.Contains(q, `start="20261016T150000Z"`) || !strings.Contains(q, "VEVENT") {
			t.Errorf("query %s", q)
		}
	}
	// What it kept serves a restart while the server is down.
	srv.Close()
	s, _ := newTestServer(t, filepath.Join(dir, "data"))
	configure(t, s, `{"feeds":[`+feedConfigJSON("ops", `,"caldav":{"url":"`+srv.URL+`/dav/ops/","tokenFile":"`+tok+`"}`)+`]}`)
	if l := docs(t, s); len(l.Items) != 1 || len(l.Items[0].Document.Spec.Periods) != 1 || l.Items[0].Document.Metadata.Title != "Japan holidays" || len(l.Problems) != 1 {
		t.Errorf("after a restart: %+v", l)
	}
	// A refused sign-in is a problem.
	srv, _ = fakeCalDAV(t, holidays)
	os.WriteFile(pw, []byte("wrong"), 0o600)
	s, _ = newTestServer(t, t.TempDir())
	configure(t, s, `{"feeds":[`+feedConfigJSON("ops", `,"caldav":{"url":"`+srv.URL+`/dav/ops/","username":"alice","passwordFile":"`+pw+`"}`)+`]}`)
	if l := docs(t, s); len(l.Items) != 0 || len(l.Problems) != 1 || !strings.Contains(l.Problems[0].Message, "401") {
		t.Errorf("refused: %+v", l)
	}
	// A server's long answer to a failure is cut short, its address left out.
	long := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no calendar at "+r.URL.Path+strings.Repeat(" sorry", 1000), http.StatusInternalServerError)
	}))
	defer long.Close()
	s, _ = newTestServer(t, t.TempDir())
	configure(t, s, `{"feeds":[`+feedConfigJSON("ops", `,"caldav":{"url":"`+long.URL+`/dav/private-q7/"}`)+`]}`)
	if l := docs(t, s); len(l.Problems) != 1 || strings.Contains(l.Problems[0].Message, "q7") || len([]rune(l.Problems[0].Message)) > 400 || !strings.Contains(l.Problems[0].Message, "500") {
		t.Errorf("long failure: %+v", l.Problems)
	}
}

func TestConfig(t *testing.T) {
	ok := `"name":"jp","owner":"platform","timezone":"Asia/Tokyo"`
	for cfg, want := range map[string]string{
		`{}`: "",
		`{"interval":"5m","daysBack":0,"daysAhead":731,"feeds":[{` + ok + `,"url":"webcal://example.com/a.ics"}]}`:                              "",
		`{"feeds":[{` + ok + `,"url":"http://localhost:8000/a.ics"},{"name":"b","owner":"o","timezone":"UTC","url":"http://127.0.0.1/a.ics"}]}`: "",
		`{"interval":"4m"}`:                "interval",
		`{"interval":"25h"}`:               "interval",
		`{"daysBack":-1}`:                  "daysBack must be from 0",
		`{"daysAhead":732}`:                "daysAhead must be from 0",
		`{"daysBack":400,"daysAhead":400}`: "together",
		`{"other":1}`:                      "unknown field",
		`{"feeds":[{` + ok + `}]}`:         "exactly one of url, urlFile and caldav",
		`{"feeds":[{` + ok + `,"url":"https://a/x","urlFile":"/f"}]}`:                                                  "exactly one",
		`{"feeds":[{` + ok + `,"url":"http://example.com/a.ics"}]}`:                                                    "http is only for this host",
		`{"feeds":[{` + ok + `,"url":"http://10.0.0.1/a.ics"}]}`:                                                       "http is only for this host",
		`{"feeds":[{` + ok + `,"url":"ftp://example.com/a.ics"}]}`:                                                     "want an https:// or webcal:// URL",
		`{"feeds":[{` + ok + `,"url":"https://"}]}`:                                                                    "want an https://",
		`{"feeds":[{"name":"Bad","owner":"platform","timezone":"UTC","url":"https://a/x"}]}`:                           "name must be",
		`{"feeds":[{"name":"a","namespace":"Ops","owner":"platform","timezone":"UTC","url":"https://a/x"}]}`:           "namespace must be",
		`{"feeds":[{"name":"a","timezone":"UTC","url":"https://a/x"}]}`:                                                "owner is required",
		`{"feeds":[{"name":"a","owner":"o","url":"https://a/x"}]}`:                                                     "timezone",
		`{"feeds":[{"name":"a","owner":"o","timezone":"Mars/Olympus","url":"https://a/x"}]}`:                           "timezone",
		`{"feeds":[{"name":"a","owner":"o","timezone":"UTC","type":"Holidays","url":"https://a/x"}]}`:                  "type",
		`{"feeds":[{` + ok + `,"url":"https://a/x"},{` + ok + `,"url":"https://a/y"}]}`:                                "feeds/jp is listed twice",
		`{"feeds":[{` + ok + `,"caldav":{"url":"https://a/d/","username":"u"}}]}`:                                      "username and passwordFile go together",
		`{"feeds":[{` + ok + `,"caldav":{"url":"https://a/d/","tokenFile":"/t","username":"u","passwordFile":"/p"}}]}`: "not both",
		`{"feeds":[{` + ok + `,"caldav":{"url":"http://example.com/d/"}}]}`:                                            "caldav.url",
	} {
		_, err := parseConfig([]byte(cfg))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", cfg, err, want)
		}
	}
	many := strings.Repeat(`{"name":"x"},`, maxFeeds+1)
	if _, err := parseConfig([]byte(`{"feeds":[` + strings.TrimSuffix(many, ",") + `]}`)); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("too many feeds: %v", err)
	}
	// Errors never repeat a URL.
	if _, err := parseConfig([]byte(`{"feeds":[{` + ok + `,"url":"http://example.com/private-zz9/a.ics"}]}`)); err == nil || strings.Contains(err.Error(), "zz9") {
		t.Errorf("repeats the URL: %v", err)
	}
	// An invalid config changes nothing.
	s, _ := newTestServer(t, t.TempDir())
	if rec := call(s, "PUT", "/_kigumi/config", `{"interval":"1s"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "WaitingForConfig") {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
}

func TestFeedURL(t *testing.T) {
	if u, err := feedURL(" webcal://calendar.example.com/a.ics "); err != nil || u.String() != "https://calendar.example.com/a.ics" {
		t.Errorf("webcal: %v %v", u, err)
	}
}

func TestWindow(t *testing.T) {
	cfg := &config{DaysBack: 2, DaysAhead: 3}
	f := &feedConfig{loc: tokyo}
	// 2026-11-16 23:30 UTC is the 17th in Tokyo.
	from, to := window(cfg, f, time.Date(2026, 11, 16, 23, 30, 0, 0, time.UTC))
	if !from.Equal(day(2026, 11, 15)) || !to.Equal(day(2026, 11, 21)) {
		t.Errorf("window %v to %v", from, to)
	}
}

func TestUnauthorized(t *testing.T) {
	s, _ := newTestServer(t, t.TempDir())
	req := httptest.NewRequest("GET", documentsPath, nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("%d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/manifest", ""); rec.Code != http.StatusOK {
		t.Errorf("manifest: %d", rec.Code)
	}
	if rec := call(s, "GET", "/nope", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", rec.Code)
	}
}
