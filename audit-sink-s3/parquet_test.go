package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/parquet-go/parquet-go"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// classEvent is an event of class at time, as core writes it, numbered seq.
func classEvent(seq int, class, at string) string {
	return fmt.Sprintf(`{"schemaVersion":1,"id":"01J%d","time":%q,"type":"x.y.z","class":%q,"outcome":"success","severity":"low","activity":"logon",`+
		`"actor":{"type":"user","sub":"user:default/alice","groups":["group:default/admins"]},"resource":{"type":"entity","kind":"User","name":"bob"},`+
		`"data":{"q":"<a>&"},"emitter":{"name":"core","instance":"kigumi-0","seq":%d},"hash":"h%d"}`, seq, at, class, seq, seq)
}

// mixed is a batch of every class, over midnight, out of time order.
func mixed() (string, []string) {
	evs := []string{
		classEvent(1, "authentication", "2026-03-04T23:59:59Z"),
		classEvent(2, "api_activity", "2026-03-04T23:59:58Z"),
		classEvent(3, "authentication", "2026-03-04T23:59:57Z"),
		classEvent(4, "account_change", "2026-03-05T00:00:01Z"),
		classEvent(5, "authorization", "2026-03-05T00:00:02Z"),
	}
	return fmt.Sprintf(`{"instance":"kigumi-0","first":1,"last":5,"events":[%s],"keys":{"0123456789abcdef":%q}}`, strings.Join(evs, ","), pubKey), evs
}

// readParquet is the rows of a Parquet object, and its schema.
func readParquet(t *testing.T, body string) ([]map[string]any, *parquet.Schema) {
	t.Helper()
	f, err := parquet.OpenFile(strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("not Parquet: %v", err)
	}
	if c := f.Metadata().RowGroups[0].Columns[0].MetaData.Codec; c.String() != "ZSTD" {
		t.Errorf("codec %v", c)
	}
	r := parquet.NewReader(f)
	var rows []map[string]any
	for {
		m := map[string]any{}
		if err := r.Read(&m); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, m)
	}
	return rows, f.Schema()
}

// Each class and day of a batch is one Parquet object of OCSF events,
// sorted by time, with the class's own columns and the event as core wrote
// it in unmapped.kigumi; the checkpoint keys are beside them.
func TestKeepParquet(t *testing.T) {
	f := newFakeS3(t, "audit", false)
	cfg := baseConfig(t, f)
	cfg["format"] = "parquet"
	s := configured(t, cfg)
	batch, evs := mixed()
	if rec := do(s, "POST", auditsink.EventsPath, batch); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	want := map[string][]int{ // seqs, by object
		"kigumi-audit/authentication/eventDay=20260304/kigumi-0-00000000000000000001-00000000000000000005.parquet": {3, 1},
		"kigumi-audit/api_activity/eventDay=20260304/kigumi-0-00000000000000000001-00000000000000000005.parquet":   {2},
		"kigumi-audit/account_change/eventDay=20260305/kigumi-0-00000000000000000001-00000000000000000005.parquet": {4},
		"kigumi-audit/api_activity/eventDay=20260305/kigumi-0-00000000000000000001-00000000000000000005.parquet":   {5},
	}
	for name, seqs := range want {
		o, ok := f.object(name)
		if !ok {
			t.Errorf("no %s in %v", name, f.puts)
			continue
		}
		rows, schema := readParquet(t, o.body)
		class := strings.Split(name, "/")[1]
		var uid int
		for _, c := range specaudit.OCSFClasses() {
			if c.Name == class {
				uid = c.UID
			}
		}
		if schema.String() != ocsfSchema(uid).String() {
			t.Errorf("%s: schema\n%s", name, schema)
		}
		if len(rows) != len(seqs) {
			t.Fatalf("%s: %d rows", name, len(rows))
		}
		for i, r := range rows {
			if fmt.Sprint(r["class_uid"]) != fmt.Sprint(uid) {
				t.Errorf("%s: class %v", name, r["class_uid"])
			}
			kept := r["unmapped"].(map[string]any)["kigumi"]
			if kept != evs[seqs[i]-1] {
				t.Errorf("%s row %d: kept %v, want event %d", name, i, kept, seqs[i])
			}
		}
		if o.header.Get("Content-Type") != "application/vnd.apache.parquet" || o.header.Get("X-Amz-Meta-Kigumi-First") != "1" {
			t.Errorf("%s: headers %v", name, o.header)
		}
	}
	if len(f.puts) != len(want)+1 {
		t.Errorf("puts %v", f.puts)
	}
	if _, ok := f.object("kigumi-audit/kigumi-0/keys/0123456789abcdef.pem"); !ok {
		t.Error("the checkpoint key is not kept beside")
	}
	// Sent again, the same names.
	do(s, "POST", auditsink.EventsPath, batch)
	if names := slices.Compact(slices.Sorted(slices.Values(f.puts))); len(names) != len(want)+1 {
		t.Errorf("sent again: %v", names)
	}
}

// The columns are those spec/audit says, as Parquet types: integers as
// INT32, longs as INT64, unmapped as a map of strings.
func TestParquetSchema(t *testing.T) {
	s := ocsfSchema(6003).String()
	for _, want := range []string{"required int32 class_uid", "required int64 type_uid", "required int64 time", "optional int64 duration",
		"optional group unmapped (MAP)", "optional group resources (LIST)", "required group api", "required binary operation (STRING)"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(ocsfSchema(3002).String(), "resources") {
		t.Error("Authentication has a resources column, which OCSF does not")
	}
}

// fakeSTS answers AssumeRole for the roles it knows, with the external ID
// it expects, as one of the base keys: each role its own keys.
type fakeSTS struct {
	*httptest.Server
	mu    sync.Mutex
	calls []url.Values
}

func newFakeSTS(t *testing.T, externalID string) *fakeSTS {
	f := &fakeSTS{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		f.calls = append(f.calls, r.PostForm)
		f.mu.Unlock()
		role := r.PostForm.Get("RoleArn")
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDTEST/") || r.PostForm.Get("Action") != "AssumeRole" ||
			r.PostForm.Get("ExternalId") != externalID || !strings.Contains(role, ":role/AmazonSecurityLake-Provider-") {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>no</Message></Error></ErrorResponse>`)
			return
		}
		key := "ASIAROLE" + strings.ToUpper(strings.Split(role, "-Provider-")[1])
		fmt.Fprintf(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials><AccessKeyId>%s</AccessKeyId><SecretAccessKey>s</SecretAccessKey>`+
			`<SessionToken>t</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`, key)
	}))
	t.Cleanup(f.Close)
	return f
}

func lakeConfig(t *testing.T, f *fakeS3, sts *fakeSTS) map[string]any {
	cfg := baseConfig(t, f)
	src := func(name string) map[string]any {
		return map[string]any{"name": name, "roleArn": "arn:aws:iam::111122223333:role/AmazonSecurityLake-Provider-" + name + "-us-east-1"}
	}
	cfg["securityLake"] = map[string]any{"externalId": "kigumi-ext", "stsEndpoint": sts.URL,
		"sources": map[string]any{"authentication": src("kauth"), "account_change": src("kacct"), "api_activity": src("kapi")}}
	return cfg
}

// To Security Lake, each class goes to its custom source's location, put
// as its provider role, assumed with the external ID; no keys are put
// outside the sources.
func TestSecurityLake(t *testing.T) {
	f := newFakeS3(t, "audit", false)
	sts := newFakeSTS(t, "kigumi-ext")
	s := configured(t, lakeConfig(t, f, sts))
	if rec := do(s, "GET", "/_kigumi/health", ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"status":"False"`) {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	batch, _ := mixed()
	if rec := do(s, "POST", auditsink.EventsPath, batch); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	want := map[string]string{
		"ext/kauth/region=us-east-1/accountId=external/eventDay=20260304/kigumi-kigumi-0-00000000000000000001-00000000000000000005.parquet": "ASIAROLEKAUTH",
		"ext/kapi/region=us-east-1/accountId=external/eventDay=20260304/kigumi-kigumi-0-00000000000000000001-00000000000000000005.parquet":  "ASIAROLEKAPI",
		"ext/kacct/region=us-east-1/accountId=external/eventDay=20260305/kigumi-kigumi-0-00000000000000000001-00000000000000000005.parquet": "ASIAROLEKACCT",
		"ext/kapi/region=us-east-1/accountId=external/eventDay=20260305/kigumi-kigumi-0-00000000000000000001-00000000000000000005.parquet":  "ASIAROLEKAPI",
	}
	for name, key := range want {
		o, ok := f.object(name)
		if !ok {
			t.Errorf("no %s in %v", name, f.puts)
			continue
		}
		if !strings.HasPrefix(o.keyID, key+"-US-EAST-1") {
			t.Errorf("%s put as %s, want the role of its source", name, o.keyID)
		}
		if o.header.Get("X-Amz-Security-Token") != "t" {
			t.Errorf("%s: no session token", name)
		}
	}
	if len(f.puts) != len(want) {
		t.Errorf("puts %v: want only the sources' objects", f.puts)
	}
	f.puts = nil
	// A location as Security Lake shows it is taken as it is.
	cfg := lakeConfig(t, f, sts)
	cfg["securityLake"].(map[string]any)["sources"].(map[string]any)["api_activity"].(map[string]any)["location"] = "s3://audit/ext/kapi/2.0/"
	s = configured(t, cfg)
	do(s, "POST", auditsink.EventsPath, batch)
	if _, ok := f.object("ext/kapi/2.0/region=us-east-1/accountId=external/eventDay=20260305/kigumi-kigumi-0-00000000000000000001-00000000000000000005.parquet"); !ok {
		t.Errorf("location not taken: %v", f.puts)
	}
	if n := len(sts.calls); n != 6 {
		t.Errorf("%d AssumeRole calls: want one per source, the credentials kept until they expire", n)
	}
}

// A source whose role cannot be assumed is a failing check and a batch not
// taken: core sends it again.
func TestSecurityLakeRefused(t *testing.T) {
	f := newFakeS3(t, "audit", false)
	sts := newFakeSTS(t, "another-id")
	s := configured(t, lakeConfig(t, f, sts))
	batch, _ := mixed()
	if rec := do(s, "POST", auditsink.EventsPath, batch); rec.Code == http.StatusNoContent {
		t.Fatal("taken without the role")
	}
	k, _ := configure(mustJSON(lakeConfig(t, f, sts)))
	if err := k.(*sink).Check(t.Context()); err == nil || !strings.Contains(err.Error(), "AmazonSecurityLake-Provider-") {
		t.Errorf("check: %v", err)
	}
}

func TestLakeConfig(t *testing.T) {
	f := newFakeS3(t, "audit", false)
	sts := newFakeSTS(t, "x")
	with := func(edit func(cfg, lake map[string]any)) []byte {
		cfg := lakeConfig(t, f, sts)
		edit(cfg, cfg["securityLake"].(map[string]any))
		b, _ := json.Marshal(cfg)
		return b
	}
	for want, edit := range map[string]func(cfg, lake map[string]any){
		"prefix does not go":       func(cfg, _ map[string]any) { cfg["prefix"] = "x/" },
		"objectLock and legalHold": func(cfg, _ map[string]any) { cfg["legalHold"] = true },
		"leave format and schema":  func(cfg, _ map[string]any) { cfg["schema"] = "kigumi" },
		"needs region":             func(cfg, _ map[string]any) { delete(cfg, "region") },
		"needs externalId":         func(_, l map[string]any) { delete(l, "externalId") },
		"needs api_activity":       func(_, l map[string]any) { delete(l["sources"].(map[string]any), "api_activity") },
		"not an IAM role ARN": func(_, l map[string]any) {
			l["sources"].(map[string]any)["api_activity"].(map[string]any)["roleArn"] = "role"
		},
		"named twice": func(_, l map[string]any) {
			l["sources"].(map[string]any)["api_activity"].(map[string]any)["name"] = "kauth"
		},
		"writes no events":    func(_, l map[string]any) { l["sources"].(map[string]any)["dns_activity"] = map[string]any{} },
		"12-digit account id": func(_, l map[string]any) { l["accountId"] = "123" },
		"stsEndpoint":         func(_, l map[string]any) { l["stsEndpoint"] = "http://sts.example.com" },
		"not an s3://": func(_, l map[string]any) {
			l["sources"].(map[string]any)["api_activity"].(map[string]any)["location"] = "https://x/y"
		},
	} {
		if _, err := configure(with(edit)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if _, err := configure(with(func(_, l map[string]any) { l["accountId"] = "111122223333" })); err != nil {
		t.Error(err)
	}
	// parquet writes OCSF.
	cfg := baseConfig(t, f)
	cfg["format"], cfg["schema"] = "parquet", "kigumi"
	if _, err := configure(mustJSON(cfg)); err == nil || !strings.Contains(err.Error(), "schema must be ocsf") {
		t.Errorf("parquet with schema kigumi: %v", err)
	}
	cfg["format"] = "csv"
	delete(cfg, "schema")
	if _, err := configure(mustJSON(cfg)); err == nil || !strings.Contains(err.Error(), "jsonl or parquet") {
		t.Errorf("format csv: %v", err)
	}
}
