package main

import (
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// object is what the fake store keeps of a put.
type object struct {
	body   string
	header http.Header
	keyID  string // who put it
}

// fakeS3 is enough of S3 for the plugin: a bucket, its Object Lock
// configuration, and objects put and looked up. It refuses a locked put
// without Content-MD5, as S3 does.
type fakeS3 struct {
	*httptest.Server
	bucket string
	lock   bool
	mu     sync.Mutex
	objs   map[string]object
	puts   []string
	fail   bool
}

func newFakeS3(t *testing.T, bucket string, lock bool) *fakeS3 {
	f := &fakeS3{bucket: bucket, lock: lock, objs: map[string]object{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func s3Error(w http.ResponseWriter, code int, s3code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, s3code, s3code)
}

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/") && !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=ASIAROLE") {
		s3Error(w, http.StatusForbidden, "AccessDenied")
		return
	}
	keyID, _, _ := strings.Cut(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 Credential="), "/")
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket != f.bucket {
		s3Error(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case key == "" && r.Method == http.MethodHead:
	case key == "" && r.Method == http.MethodGet && r.URL.Query().Has("object-lock"):
		if !f.lock {
			s3Error(w, http.StatusNotFound, "ObjectLockConfigurationNotFoundError")
			return
		}
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`)
	case r.Method == http.MethodPut:
		if f.fail {
			s3Error(w, http.StatusServiceUnavailable, "SlowDown")
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Amz-Decoded-Content-Length") != "" {
			body = unchunk(body)
		}
		if r.Header.Get("X-Amz-Object-Lock-Mode") != "" {
			if !f.lock {
				s3Error(w, http.StatusBadRequest, "InvalidRequest")
				return
			}
			sum := md5.Sum(body)
			if r.Header.Get("Content-Md5") != base64.StdEncoding.EncodeToString(sum[:]) {
				s3Error(w, http.StatusBadRequest, "InvalidDigest")
				return
			}
		}
		f.objs[key] = object{string(body), r.Header.Clone(), keyID}
		f.puts = append(f.puts, key)
		w.Header().Set("ETag", `"e"`)
	case r.Method == http.MethodHead:
		o, ok := f.objs[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(o.body)))
		w.Header().Set("ETag", `"e"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	default:
		s3Error(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func (f *fakeS3) object(key string) (object, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.objs[key]
	return o, ok
}

// unchunk decodes an aws-chunked body: <hex size>;chunk-signature=...\r\n
// <data>\r\n, until a chunk of size 0.
func unchunk(b []byte) []byte {
	var out []byte
	for len(b) > 0 {
		head, rest, ok := strings.Cut(string(b), "\r\n")
		if !ok {
			break
		}
		sizeHex, _, _ := strings.Cut(head, ";")
		var n int
		fmt.Sscanf(sizeHex, "%x", &n)
		if n == 0 || len(rest) < n {
			break
		}
		out = append(out, rest[:n]...)
		b = []byte(strings.TrimPrefix(rest[n:], "\r\n"))
	}
	return out
}
