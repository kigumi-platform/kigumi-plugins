package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	ecrRegistryHost = "123456789012.dkr.ecr.eu-west-1.amazonaws.com"
	ecrPath         = "/_kigumi/cap/registry.v1/repositories/default/on-ecr/tags"
)

// fakeAWS is ECR's API (GetAuthorizationToken, JSON 1.1) and STS's
// (AssumeRole, query), on one server, as AWS_ENDPOINT_URL_ECR and _STS
// point the SDK at it.
type fakeAWS struct {
	srv *httptest.Server

	mu       sync.Mutex
	password string   // what the token it gives is for
	keys     []string // the access key each token request was signed with
	refuse   bool
	assumed  []string // RoleArn, ExternalId of each AssumeRole
}

func newFakeAWS(t *testing.T) *fakeAWS {
	a := &fakeAWS{password: "ecr-pass-1"}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		auth := r.Header.Get("Authorization")
		_, rest, _ := strings.Cut(auth, "Credential=")
		key, _, _ := strings.Cut(rest, "/")
		if r.Header.Get("X-Amz-Target") == "AmazonEC2ContainerRegistry_V20150921.GetAuthorizationToken" {
			if !strings.Contains(rest, "/eu-west-1/ecr/") {
				t.Errorf("token request scope: %s", auth)
			}
			a.keys = append(a.keys, key)
			if a.refuse {
				w.Header().Set("Content-Type", "application/x-amz-json-1.1")
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"__type":"AccessDeniedException","message":"not authorized to perform ecr:GetAuthorizationToken"}`))
				return
			}
			w.Header().Set("Content-Type", "application/x-amz-json-1.1")
			fmt.Fprintf(w, `{"authorizationData":[{"authorizationToken":%q,"expiresAt":%d,"proxyEndpoint":"https://%s"}]}`,
				base64.StdEncoding.EncodeToString([]byte("AWS:"+a.password)), time.Now().Add(12*time.Hour).Unix(), ecrRegistryHost)
			return
		}
		r.ParseForm()
		if r.Form.Get("Action") != "AssumeRole" {
			t.Errorf("unexpected AWS call: %s %v", r.Header.Get("X-Amz-Target"), r.Form)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		a.assumed = append(a.assumed, r.Form.Get("RoleArn")+" "+r.Form.Get("ExternalId")+" "+r.Form.Get("RoleSessionName"))
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials>
<AccessKeyId>ASIAROLE</AccessKeyId><SecretAccessKey>role-secret</SecretAccessKey><SessionToken>role-session</SessionToken><Expiration>%s</Expiration>
</Credentials><AssumedRoleUser><Arn>arn:aws:sts::123456789012:assumed-role/read/kigumi-registry</Arn><AssumedRoleId>AROA:kigumi-registry</AssumedRoleId></AssumedRoleUser></AssumeRoleResult></AssumeRoleResponse>`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *fakeAWS) calls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.keys...)
}

// ecrRig is the tag rig with its on-ecr Repository's registry served by a
// fake that takes ECR's Basic credential, and AWS faked.
func ecrRig(t *testing.T, read string) (*rig, *fakeOCI, *fakeAWS) {
	g, f, _ := tagRig(t)
	f.basic.Store("ecr-pass-1")
	f.tag("acme/app", "2.0.0", f.image("amd64", "2026-01-01T00:00:00Z"))
	a := newFakeAWS(t)
	home := t.TempDir()
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "AKIDTEST", "AWS_SECRET_ACCESS_KEY": "test-secret", "AWS_SESSION_TOKEN": "",
		"AWS_ENDPOINT_URL_ECR": a.srv.URL, "AWS_ENDPOINT_URL_STS": a.srv.URL, "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_CONFIG_FILE": filepath.Join(home, "config"), "AWS_SHARED_CREDENTIALS_FILE": filepath.Join(home, "credentials"),
		"AWS_PROFILE": "", "AWS_REGION": "", "AWS_ROLE_ARN": "", "AWS_WEB_IDENTITY_TOKEN_FILE": "",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI": "", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "",
	} {
		t.Setenv(k, v)
	}
	// The registry's host is ECR's; its API is the fake's, trusted as the
	// name its certificate has.
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	testTransport = func(tr *http.Transport) {
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: "example.com"}
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == ecrRegistryHost+":443" {
				addr = f.host()
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
	}
	t.Cleanup(func() { testTransport = nil })
	g.configure(fmt.Sprintf(`{"registries": [{"id": "ecr", "type": "ecr", "host": %q, "read": %s}]}`, ecrRegistryHost, read))
	return g, f, a
}

func TestECRTags(t *testing.T) {
	g, f, a := ecrRig(t, `{"source": "aws", "aws": {}}`)
	tags := func(query string) tagsAnswer {
		t.Helper()
		rec := g.do("GET", ecrPath+query, "alice", nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("ECR tags: %d %s", rec.Code, rec.Body)
		}
		var ans tagsAnswer
		json.Unmarshal(rec.Body.Bytes(), &ans)
		return ans
	}
	if ans := tags("?limit=5"); len(ans.Items) == 0 || ans.Image != ecrRegistryHost+"/acme/app" || ans.RegistryTitle != "Amazon ECR" {
		t.Fatalf("ECR tags: %+v", ans)
	}
	// The token is kept: a second read asks AWS nothing.
	tags("?limit=6")
	if got := a.calls(); len(got) != 1 || got[0] != "AKIDTEST" {
		t.Fatalf("token requests: %v", got)
	}
	// A token the registry stops taking is asked for again, once.
	a.mu.Lock()
	a.password = "ecr-pass-2"
	a.mu.Unlock()
	f.basic.Store("ecr-pass-2")
	tags("?limit=7")
	if got := a.calls(); len(got) != 2 {
		t.Fatalf("token requests after a refusal: %v", got)
	}
	// Its tabs show now.
	rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity=repository:default/on-ecr", "alice", nil, "")
	if !strings.Contains(rec.Body.String(), `"tags":{"present":true}`) {
		t.Errorf("presence: %s", rec.Body)
	}

	// AWS refusing the token is a refused read, which names the config.
	a.mu.Lock()
	a.refuse = true
	a.mu.Unlock()
	f.basic.Store("ecr-pass-3")
	rec = g.do("GET", ecrPath+"?limit=8", "alice", nil, "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "registries.ecr.read") || strings.Contains(rec.Body.String(), "ecr-pass") {
		t.Fatalf("refused token: %d %s", rec.Code, rec.Body)
	}
}

func TestECRRole(t *testing.T) {
	g, _, a := ecrRig(t, `{"source": "aws", "aws": {"roleArn": "arn:aws:iam::123456789012:role/read", "externalId": "kigumi-ext"}}`)
	if rec := g.do("GET", ecrPath, "alice", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("ECR tags as a role: %d %s", rec.Code, rec.Body)
	}
	// The token is asked for as the role, assumed with the external ID.
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.assumed) != 1 || a.assumed[0] != "arn:aws:iam::123456789012:role/read kigumi-ext kigumi-registry-ecr" {
		t.Errorf("assumed: %v", a.assumed)
	}
	if len(a.keys) != 1 || a.keys[0] != "ASIAROLE" {
		t.Errorf("token requests signed with %v, want the role's key", a.keys)
	}
}
