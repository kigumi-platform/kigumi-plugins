package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/minio/minio-go/v7"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
)

// TestRealStore runs against a real store, when AUDIT_SINK_S3_ENDPOINT,
// _REGION, _BUCKET, _ACCESS_KEY and _SECRET_KEY are set. It makes the
// bucket with Object Lock on when it is not there, puts a batch locked in
// governance mode for one day, checks the store holds the lock, and that
// deleting the object's version is refused. Clean up with
// s3:BypassGovernanceRetention.
func TestRealStore(t *testing.T) {
	env := func(k string) string { return os.Getenv("AUDIT_SINK_S3_" + k) }
	if env("ENDPOINT") == "" {
		t.Skip("set AUDIT_SINK_S3_ENDPOINT and the rest to run against a real store")
	}
	dir := t.TempDir()
	id, secret := filepath.Join(dir, "id"), filepath.Join(dir, "secret")
	os.WriteFile(id, []byte(env("ACCESS_KEY")), 0o600)
	os.WriteFile(secret, []byte(env("SECRET_KEY")), 0o600)
	cfg := map[string]any{"endpoint": env("ENDPOINT"), "region": env("REGION"), "bucket": env("BUCKET"), "pathStyle": true,
		"prefix": "kigumi-test/", "accessKeyFile": id, "secretKeyFile": secret,
		"objectLock": map[string]any{"mode": "governance", "retainDays": 1}}
	k, err := configure(mustJSON(cfg))
	if err != nil {
		t.Fatal(err)
	}
	sk := k.(*sink)
	if ok, err := sk.client.BucketExists(t.Context(), env("BUCKET")); err != nil {
		t.Fatal(err)
	} else if !ok {
		if err := sk.client.MakeBucket(t.Context(), env("BUCKET"), minio.MakeBucketOptions{Region: env("REGION"), ObjectLocking: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.Check(t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	s := configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 2, true)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	name := "kigumi-test/kigumi-0/2026/03/04/00000000000000000001-00000000000000000002.jsonl"
	info, err := sk.client.StatObject(t.Context(), env("BUCKET"), name, minio.StatObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mode, until, err := sk.client.GetObjectRetention(t.Context(), env("BUCKET"), name, info.VersionID)
	if err != nil || mode == nil || *mode != minio.Governance || until == nil {
		t.Fatalf("retention %v %v: %v", mode, until, err)
	}
	if err := sk.client.RemoveObject(t.Context(), env("BUCKET"), name, minio.RemoveObjectOptions{VersionID: info.VersionID}); err == nil {
		t.Error("a locked version was deleted")
	}
}
