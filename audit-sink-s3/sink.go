package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/encrypt"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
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
		// prefix, schema and format have no default keyword: core would
		// fill it in, and securityLake must know whether they were given.
		"prefix": map[string]any{"type": "string",
			"description": "Put before every object's name, default kigumi-audit/; objects are <prefix><instance>/<yyyy>/<mm>/<dd>/<first>-<last>.jsonl (.ocsf.jsonl with schema ocsf)"},
		"schema": schemaOption(),
		"format": map[string]any{"type": "string", "enum": []string{formatJSONLines, formatParquet},
			"description": "jsonl (default): one object of JSON lines per batch; parquet: Apache Parquet, for data lakes and Athena, one object per OCSF class and day (UTC) of a batch at <prefix><class>/eventDay=<yyyymmdd>/<instance>-<first>-<last>.parquet. parquet writes OCSF events (schema ocsf)"},
		"securityLake": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"externalId", "sources"},
			"description": "Write to Amazon Security Lake custom sources: Parquet OCSF events of each class to its source, as the source's provider role. Sets format parquet and schema ocsf; region is required; prefix, objectLock and legalHold do not go with it",
			"properties": map[string]any{
				"accountId":   map[string]any{"type": "string", "default": "external", "description": "The accountId partition of the objects: the AWS account the events are about, or external for events from outside AWS"},
				"externalId":  map[string]any{"type": "string", "description": "The external ID given when the custom sources were added, which their provider roles ask for"},
				"stsEndpoint": map[string]any{"type": "string", "format": "uri", "description": "The STS endpoint roles are assumed at; default https://sts.<region>.amazonaws.com"},
				"sources": map[string]any{"type": "object", "additionalProperties": false, "required": ocsfClassNames(),
					"description": "The custom source of each OCSF class kigumi writes: its name and its provider role (AmazonSecurityLake-Provider-<name>-<region>)",
					"properties":  lakeSourceProperties()},
			}},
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
	Format     string `json:"format"`

	SecurityLake *securityLake `json:"securityLake"`
}

// The formats objects are written in.
const (
	formatJSONLines = "jsonl"
	formatParquet   = "parquet"
)

type securityLake struct {
	AccountID   string                `json:"accountId"`
	ExternalID  string                `json:"externalId"`
	STSEndpoint string                `json:"stsEndpoint"`
	Sources     map[string]lakeSource `json:"sources"`
}

// lakeSource is a Security Lake custom source: the events of one OCSF
// class.
type lakeSource struct {
	Name     string `json:"name"`
	RoleARN  string `json:"roleArn"`
	Location string `json:"location"`

	bucket, prefix string // of Location, or the config's bucket and ext/<name>/
}

// schemaOption is the SDK's schema option, its default said rather than a
// keyword: kigumi, or ocsf with format parquet or securityLake.
func schemaOption() map[string]any {
	o := maps.Clone(auditsink.SchemaOption)
	delete(o, "default")
	o["description"] = o["description"].(string) + ". Default kigumi; ocsf with format parquet or securityLake"
	return o
}

func ocsfClassNames() []string {
	var names []string
	for _, c := range specaudit.OCSFClasses() {
		names = append(names, c.Name)
	}
	return names
}

func lakeSourceProperties() map[string]any {
	props := map[string]any{}
	for _, c := range specaudit.OCSFClasses() {
		props[c.Name] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"name", "roleArn"},
			"description": fmt.Sprintf("The custom source of %s (%d) events", c.Caption, c.UID),
			"properties": map[string]any{
				"name":    map[string]any{"type": "string", "description": "The custom source's name"},
				"roleArn": map[string]any{"type": "string", "description": "Its provider role, such as arn:aws:iam::111122223333:role/AmazonSecurityLake-Provider-<name>-<region>"},
				"location": map[string]any{"type": "string",
					"description": "Its location as Security Lake shows it, such as s3://aws-security-data-lake-<region>-<id>/ext/<name>/; default ext/<name>/ in bucket"},
			}}
	}
	return props
}

var (
	// sourceNameRE is a custom source name as Security Lake takes it.
	sourceNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	roleARNRE    = regexp.MustCompile(`^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]{1,512}$`)
	accountIDRE  = regexp.MustCompile(`^([0-9]{12}|external[A-Za-z0-9_-]{0,64})$`)
)

// bucketRE is a bucket name as S3 takes it.
var bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func configure(raw []byte) (auditsink.Keeper, error) {
	// prefix, schema and format default after decoding: securityLake must
	// know whether they were given.
	c := config{Endpoint: "https://s3.amazonaws.com", Encryption: "none"}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if err := c.defaults(); err != nil {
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
	newClient := func(creds *credentials.Credentials) (*minio.Client, error) {
		return minio.New(u.Host, &minio.Options{Creds: creds, Secure: u.Scheme == "https", Region: c.Region, BucketLookup: lookup, Transport: tr})
	}
	client, err := newClient(creds)
	if err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	s := &sink{cfg: c, client: client, keys: map[string]bool{}, now: time.Now}
	if l := c.SecurityLake; l != nil {
		// Each source is written as its own provider role, assumed with
		// the credentials above.
		s.lake = map[int]*minio.Client{}
		for _, cl := range specaudit.OCSFClasses() {
			src := l.Sources[cl.Name]
			assumed := credentials.New(&assumeRole{base: creds, endpoint: l.STSEndpoint, region: c.Region, role: src.RoleARN,
				externalID: l.ExternalID, client: &http.Client{Transport: tr, Timeout: 30 * time.Second}})
			if s.lake[cl.UID], err = newClient(assumed); err != nil {
				return nil, fmt.Errorf("invalid config: %w", err)
			}
		}
	}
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

// defaults fills in prefix, schema and format, and checks how they and
// securityLake go together.
func (c *config) defaults() error {
	l := c.SecurityLake
	if l == nil {
		if c.Prefix == "" {
			c.Prefix = "kigumi-audit/"
		}
		if c.Format == "" {
			c.Format = formatJSONLines
		}
		if c.Schema == "" {
			c.Schema = auditsink.SchemaKigumi
			if c.Format == formatParquet {
				c.Schema = auditsink.SchemaOCSF
			}
		}
		switch {
		case c.Format != formatJSONLines && c.Format != formatParquet:
			return fmt.Errorf("format %q is jsonl or parquet", c.Format)
		case c.Format == formatParquet && c.Schema != auditsink.SchemaOCSF:
			return errors.New("format parquet writes OCSF events: schema must be ocsf")
		}
		return nil
	}
	switch {
	case c.Prefix != "":
		return errors.New("prefix does not go with securityLake: each source's objects go where Security Lake says")
	case c.ObjectLock != nil || c.LegalHold:
		return errors.New("objectLock and legalHold do not go with securityLake: Security Lake keeps its objects as its own retention says")
	case c.Format != "" && c.Format != formatParquet || c.Schema != "" && c.Schema != auditsink.SchemaOCSF:
		return errors.New("securityLake takes Parquet OCSF events: leave format and schema out, or set parquet and ocsf")
	case c.Region == "":
		return errors.New("securityLake needs region, the data lake's region")
	case l.ExternalID == "":
		return errors.New("securityLake needs externalId, the one the custom sources were given")
	}
	c.Format, c.Schema = formatParquet, auditsink.SchemaOCSF
	if l.AccountID == "" {
		l.AccountID = "external"
	}
	if !accountIDRE.MatchString(l.AccountID) {
		return fmt.Errorf("securityLake.accountId %q is a 12-digit account id or external", l.AccountID)
	}
	if l.STSEndpoint == "" {
		l.STSEndpoint = "https://sts." + c.Region + ".amazonaws.com"
	}
	if u, err := url.Parse(l.STSEndpoint); err != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname())) {
		return fmt.Errorf("securityLake.stsEndpoint %q is not an https URL", l.STSEndpoint)
	}
	names := map[string]bool{}
	for _, cl := range specaudit.OCSFClasses() {
		src, ok := l.Sources[cl.Name]
		switch {
		case !ok:
			return fmt.Errorf("securityLake.sources needs %s, for %s events: every class kigumi writes has its source", cl.Name, cl.Caption)
		case !sourceNameRE.MatchString(src.Name):
			return fmt.Errorf("securityLake.sources.%s.name %q is not a custom source name", cl.Name, src.Name)
		case !roleARNRE.MatchString(src.RoleARN):
			return fmt.Errorf("securityLake.sources.%s.roleArn %q is not an IAM role ARN", cl.Name, src.RoleARN)
		case names[src.Name]:
			return fmt.Errorf("securityLake.sources: %s is named twice: each class has a source of its own", src.Name)
		}
		names[src.Name] = true
		src.bucket, src.prefix = c.Bucket, "ext/"+src.Name+"/"
		if src.Location != "" {
			u, err := url.Parse(src.Location)
			if err != nil || u.Scheme != "s3" || !bucketRE.MatchString(u.Host) || strings.Contains(u.Path, "..") {
				return fmt.Errorf("securityLake.sources.%s.location %q is not an s3://<bucket>/<path> URL", cl.Name, src.Location)
			}
			src.bucket, src.prefix = u.Host, strings.TrimPrefix(strings.TrimSuffix(u.Path, "/")+"/", "/")
		}
		l.Sources[cl.Name] = src
	}
	for name := range l.Sources {
		if !slices.Contains(ocsfClassNames(), name) {
			return fmt.Errorf("securityLake.sources.%s: kigumi writes no events of that class", name)
		}
	}
	return nil
}

// assumeRole is credentials of role, assumed with externalID on top of
// base, renewed before they expire. base is read again at each renewal,
// so rotated keys are taken.
type assumeRole struct {
	base                               *credentials.Credentials
	endpoint, region, role, externalID string
	client                             *http.Client
	current                            *credentials.STSAssumeRole
}

func (a *assumeRole) Retrieve() (credentials.Value, error) {
	return a.RetrieveWithCredContext(nil)
}

func (a *assumeRole) RetrieveWithCredContext(cc *credentials.CredContext) (credentials.Value, error) {
	v, err := a.base.GetWithContext(cc)
	if err != nil {
		return credentials.Value{}, fmt.Errorf("credentials to assume %s with: %w", a.role, err)
	}
	p := &credentials.STSAssumeRole{Client: a.client, STSEndpoint: a.endpoint, Options: credentials.STSAssumeRoleOptions{
		AccessKey: v.AccessKeyID, SecretKey: v.SecretAccessKey, SessionToken: v.SessionToken, Location: a.region,
		RoleARN: a.role, RoleSessionName: "kigumi-audit-sink-s3", ExternalID: a.externalID, DurationSeconds: 3600}}
	out, err := p.RetrieveWithCredContext(cc)
	if err != nil {
		return credentials.Value{}, fmt.Errorf("assume %s: %w", a.role, err)
	}
	a.current = p
	return out, nil
}

func (a *assumeRole) IsExpired() bool { return a.current == nil || a.current.IsExpired() }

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
	// lake are the clients of the Security Lake sources, by OCSF class.
	lake map[int]*minio.Client
	sse  encrypt.ServerSide
	now  func() time.Time

	mu   sync.Mutex
	keys map[string]bool // the checkpoint keys stored
}

func (s *sink) Close() error { return nil }

// Check makes sure the bucket is there and, with objectLock or legalHold,
// has Object Lock on: without it, a lock or hold asked for is not kept.
func (s *sink) Check(ctx context.Context) error {
	if s.lake != nil {
		// A provider role may write its source and do nothing else: it
		// is checked by assuming it.
		for _, cl := range specaudit.OCSFClasses() {
			if _, err := s.lake[cl.UID].GetCreds(); err != nil {
				return err
			}
		}
		return nil
	}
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
	if s.cfg.Format == formatParquet {
		return s.keepParquet(ctx, b)
	}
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

// keepParquet puts b as Parquet objects, one per OCSF class and day: in a
// Security Lake source's location as its provider role, else under prefix
// with the checkpoint keys beside. Each is named by the batch's first and
// last seq, so a batch sent again is put again at the same names.
func (s *sink) keepParquet(ctx context.Context, b auditsink.Batch) error {
	groups, err := groupOCSF(b.Events)
	if err != nil {
		return err
	}
	if s.lake == nil {
		for kid, pem := range b.Keys {
			if err := s.putKey(ctx, b.Instance, kid, pem); err != nil {
				return err
			}
		}
	}
	for _, g := range groups {
		body, err := encodeParquet(g)
		if err != nil {
			return err
		}
		client, bucket := s.client, s.cfg.Bucket
		name := fmt.Sprintf("%s%s/eventDay=%s/%s-%020d-%020d.parquet", s.cfg.Prefix, g.class.Name, g.day, b.Instance, b.First, b.Last)
		if l := s.cfg.SecurityLake; l != nil {
			src := l.Sources[g.class.Name]
			client, bucket = s.lake[g.class.UID], src.bucket
			name = fmt.Sprintf("%sregion=%s/accountId=%s/eventDay=%s/kigumi-%s-%020d-%020d.parquet",
				src.prefix, s.cfg.Region, l.AccountID, g.day, b.Instance, b.First, b.Last)
		}
		opts := s.options("application/vnd.apache.parquet")
		opts.UserMetadata = map[string]string{"kigumi-instance": b.Instance, "kigumi-first": fmt.Sprint(b.First), "kigumi-last": fmt.Sprint(b.Last)}
		if _, err := client.PutObject(ctx, bucket, name, bytes.NewReader(body), int64(len(body)), opts); err != nil {
			return fmt.Errorf("put %s: %w", name, err)
		}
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
