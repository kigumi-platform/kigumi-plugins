package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/encrypt"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
)

var configSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"bucket"},
	"properties": map[string]any{
		"endpoint": map[string]any{"type": "string", "format": "uri", "default": "https://s3.amazonaws.com",
			"description": "The object storage's URL: https, or http to a loopback address only. Such as https://s3.eu-central-1.amazonaws.com, or a MinIO, Ceph or R2 endpoint"},
		"region": map[string]any{"type": "string", "description": "The bucket's region, such as eu-central-1; default asked of the storage"},
		"bucket": map[string]any{"type": "string", "description": "The bucket events go in. With objectLock it must have Object Lock on"},
		"prefix": map[string]any{"type": "string", "default": "kigumi-audit/",
			"description": "Put before every object's name; objects are <prefix><instance>/<yyyy>/<mm>/<dd>/<first>-<last>.jsonl (.ocsf.jsonl with schema ocsf)"},
		"schema": auditsink.SchemaOption,
		"pathStyle": map[string]any{"type": "boolean", "default": false,
			"description": "Address the bucket in the path (https://host/bucket/...), as many S3-compatible stores need, rather than in the host name"},
		"accessKeyFile": map[string]any{"type": "string",
			"description": "A file holding the access key id, with secretKeyFile, read for each request so new keys take effect without a restart. Unset, the AWS environment (AWS_ACCESS_KEY_ID, AWS_WEB_IDENTITY_TOKEN_FILE) or the instance's role"},
		"secretKeyFile": map[string]any{"type": "string", "description": "A file holding the secret access key, such as a mounted secret; with accessKeyFile"},
		"objectLock": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"mode", "retainDays"},
			"description": "Lock each object for retainDays: nobody, the account's root included in compliance mode, can delete or change it before. The bucket must have Object Lock on; the plugin checks it",
			"properties": map[string]any{
				"mode":       map[string]any{"type": "string", "enum": []string{"compliance", "governance"}, "description": "compliance: no one can lift the lock; governance: those with s3:BypassGovernanceRetention can"},
				"retainDays": map[string]any{"type": "integer", "minimum": 1, "maximum": 36500, "description": "How many days each object is locked, such as 2555 for seven years"},
			}},
		"legalHold": map[string]any{"type": "boolean", "default": false,
			"description": "Put each new object under an S3 legal hold, which keeps it, whatever its retention, until someone with s3:PutObjectLegalHold lifts it, such as while a lawsuit needs the trail. Objects written before keep what they had. The bucket must have Object Lock on; the plugin checks it"},
		"encryption": map[string]any{"type": "string", "enum": []string{"none", "s3", "kms"}, "default": "none",
			"description": "Server-side encryption of the objects: none (the bucket's default), s3 (SSE-S3) or kms (SSE-KMS, with kmsKeyId)"},
		"kmsKeyId": map[string]any{"type": "string", "description": "The KMS key for encryption kms; default the account's S3 key"},
		"caFile":   map[string]any{"type": "string", "description": "A PEM file of the certificate authorities to trust for the endpoint; default the system's"},
	},
}

type config struct {
	Endpoint      string `json:"endpoint"`
	Region        string `json:"region"`
	Bucket        string `json:"bucket"`
	Prefix        string `json:"prefix"`
	PathStyle     bool   `json:"pathStyle"`
	AccessKeyFile string `json:"accessKeyFile"`
	SecretKeyFile string `json:"secretKeyFile"`
	ObjectLock    *struct {
		Mode       string `json:"mode"`
		RetainDays int    `json:"retainDays"`
	} `json:"objectLock"`
	LegalHold  bool   `json:"legalHold"`
	Encryption string `json:"encryption"`
	KMSKeyID   string `json:"kmsKeyId"`
	CAFile     string `json:"caFile"`
	Schema     string `json:"schema"`
}

// bucketRE is a bucket name as S3 takes it.
var bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func configure(raw []byte) (auditsink.Keeper, error) {
	c := config{Endpoint: "https://s3.amazonaws.com", Prefix: "kigumi-audit/", Encryption: "none", Schema: auditsink.SchemaKigumi}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	u, err := url.Parse(c.Endpoint)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || (u.Path != "" && u.Path != "/"):
		return nil, fmt.Errorf("invalid config: endpoint %q is not an http(s) URL without a path", c.Endpoint)
	case u.Scheme == "http" && !loopback(u.Hostname()):
		return nil, errors.New("invalid config: endpoint must be https: audit events and the credentials would cross the network in the clear")
	case u.User != nil:
		return nil, errors.New("invalid config: endpoint must not hold credentials; use accessKeyFile and secretKeyFile")
	case !bucketRE.MatchString(c.Bucket):
		return nil, fmt.Errorf("invalid config: bucket %q is not a bucket name", c.Bucket)
	case strings.HasPrefix(c.Prefix, "/") || strings.Contains(c.Prefix, ".."):
		return nil, errors.New("invalid config: prefix must not start with / or hold ..")
	case (c.AccessKeyFile == "") != (c.SecretKeyFile == ""):
		return nil, errors.New("invalid config: accessKeyFile and secretKeyFile go together")
	case c.Encryption != "none" && c.Encryption != "s3" && c.Encryption != "kms":
		return nil, fmt.Errorf("invalid config: encryption %q is none, s3 or kms", c.Encryption)
	case c.KMSKeyID != "" && c.Encryption != "kms":
		return nil, errors.New("invalid config: kmsKeyId goes with encryption kms")
	case auditsink.CheckSchema(c.Schema) != nil:
		return nil, fmt.Errorf("invalid config: %w", auditsink.CheckSchema(c.Schema))
	}
	if l := c.ObjectLock; l != nil && (l.Mode != "compliance" && l.Mode != "governance" || l.RetainDays < 1 || l.RetainDays > 36500) {
		return nil, errors.New("invalid config: objectLock is a mode, compliance or governance, and retainDays, 1 to 36500")
	}
	var creds *credentials.Credentials
	if c.AccessKeyFile != "" {
		p := &fileKeys{id: c.AccessKeyFile, secret: c.SecretKeyFile}
		if _, err := p.Retrieve(); err != nil {
			return nil, fmt.Errorf("invalid config: %w", err)
		}
		creds = credentials.New(p)
	} else {
		creds = credentials.NewChainCredentials([]credentials.Provider{&credentials.EnvAWS{}, &credentials.IAM{}})
	}
	tr, err := minio.DefaultTransport(u.Scheme == "https")
	if err != nil {
		return nil, err
	}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("invalid config: caFile: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid config: caFile holds no PEM certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	lookup := minio.BucketLookupAuto
	if c.PathStyle {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(u.Host, &minio.Options{Creds: creds, Secure: u.Scheme == "https", Region: c.Region, BucketLookup: lookup, Transport: tr})
	if err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	s := &sink{cfg: c, client: client, keys: map[string]bool{}, now: time.Now}
	switch c.Encryption {
	case "s3":
		s.sse = encrypt.NewSSE()
	case "kms":
		if s.sse, err = encrypt.NewSSEKMS(c.KMSKeyID, nil); err != nil {
			return nil, fmt.Errorf("invalid config: kmsKeyId: %w", err)
		}
	}
	return s, nil
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// fileKeys are credentials read from files at each request.
type fileKeys struct{ id, secret string }

func (f *fileKeys) Retrieve() (credentials.Value, error) {
	read := func(p string) (string, error) {
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		v := strings.TrimSpace(string(b))
		if v == "" || strings.ContainsAny(v, "\r\n") {
			return "", fmt.Errorf("%s must hold one non-empty line", p)
		}
		return v, nil
	}
	id, err := read(f.id)
	if err != nil {
		return credentials.Value{}, err
	}
	secret, err := read(f.secret)
	if err != nil {
		return credentials.Value{}, err
	}
	return credentials.Value{AccessKeyID: id, SecretAccessKey: secret, SignerType: credentials.SignatureV4}, nil
}

func (f *fileKeys) RetrieveWithCredContext(*credentials.CredContext) (credentials.Value, error) {
	return f.Retrieve()
}

func (f *fileKeys) IsExpired() bool { return true }

type sink struct {
	cfg    config
	client *minio.Client
	sse    encrypt.ServerSide
	now    func() time.Time

	mu   sync.Mutex
	keys map[string]bool // the checkpoint keys stored
}

func (s *sink) Close() error { return nil }

// Check makes sure the bucket is there and, with objectLock or legalHold,
// has Object Lock on: without it, a lock or hold asked for is not kept.
func (s *sink) Check(ctx context.Context) error {
	ok, err := s.client.BucketExists(ctx, s.cfg.Bucket)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("bucket %s does not exist", s.cfg.Bucket)
	}
	if s.cfg.ObjectLock != nil || s.cfg.LegalHold {
		enabled, _, _, _, err := s.client.GetObjectLockConfig(ctx, s.cfg.Bucket)
		if err != nil {
			return fmt.Errorf("bucket %s: Object Lock: %w", s.cfg.Bucket, err)
		}
		if enabled != "Enabled" {
			return fmt.Errorf("bucket %s does not have Object Lock on, which objectLock and legalHold need", s.cfg.Bucket)
		}
	}
	return nil
}

// objectName is where batch b is kept: by instance and the day of its
// first event, named by its first and last seq, so names sort by seq.
func (s *sink) objectName(b auditsink.Batch, first time.Time) string {
	ext := ".jsonl"
	if s.cfg.Schema == auditsink.SchemaOCSF {
		ext = ".ocsf.jsonl"
	}
	return fmt.Sprintf("%s%s/%s/%020d-%020d%s", s.cfg.Prefix, b.Instance, first.UTC().Format("2006/01/02"), b.First, b.Last, ext)
}

// Keep puts b as one object of JSON lines, with the public keys of its
// checkpoints beside, each locked as objectLock says. OCSF objects keep
// the keys too: the events they hold whole verify with them.
func (s *sink) Keep(ctx context.Context, b auditsink.Batch) error {
	for kid, pem := range b.Keys {
		if err := s.putKey(ctx, b.Instance, kid, pem); err != nil {
			return err
		}
	}
	events, err := b.As(s.cfg.Schema)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, raw := range events {
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	opts := s.options("application/x-ndjson")
	opts.UserMetadata = map[string]string{"kigumi-instance": b.Instance, "kigumi-first": fmt.Sprint(b.First), "kigumi-last": fmt.Sprint(b.Last)}
	name := s.objectName(b, b.Heads()[0].Time)
	if _, err := s.client.PutObject(ctx, s.cfg.Bucket, name, &buf, int64(buf.Len()), opts); err != nil {
		return fmt.Errorf("put %s: %w", name, err)
	}
	return nil
}

// putKey keeps a checkpoint key at <prefix><instance>/keys/<kid>.pem, once.
func (s *sink) putKey(ctx context.Context, instance, kid, pem string) error {
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(kid) {
		return fmt.Errorf("key id %q is not a key id", kid)
	}
	name := path.Join(strings.TrimSuffix(s.cfg.Prefix, "/"), instance, "keys", kid+".pem")
	s.mu.Lock()
	done := s.keys[name]
	s.mu.Unlock()
	if done {
		return nil
	}
	if _, err := s.client.StatObject(ctx, s.cfg.Bucket, name, minio.StatObjectOptions{}); err != nil {
		if minio.ToErrorResponse(err).StatusCode != http.StatusNotFound {
			return fmt.Errorf("stat %s: %w", name, err)
		}
		if _, err := s.client.PutObject(ctx, s.cfg.Bucket, name, strings.NewReader(pem), int64(len(pem)), s.options("application/x-pem-file")); err != nil {
			return fmt.Errorf("put %s: %w", name, err)
		}
	}
	s.mu.Lock()
	s.keys[name] = true
	s.mu.Unlock()
	return nil
}

func (s *sink) options(contentType string) minio.PutObjectOptions {
	// Object Lock needs a checksum of the content.
	o := minio.PutObjectOptions{ContentType: contentType, SendContentMd5: true, ServerSideEncryption: s.sse}
	if l := s.cfg.ObjectLock; l != nil {
		o.Mode = minio.Compliance
		if l.Mode == "governance" {
			o.Mode = minio.Governance
		}
		o.RetainUntilDate = s.now().UTC().Add(time.Duration(l.RetainDays) * 24 * time.Hour)
	}
	if s.cfg.LegalHold {
		o.LegalHold = minio.LegalHoldEnabled
	}
	return o
}
