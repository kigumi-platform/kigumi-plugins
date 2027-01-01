// Package download reads a public list, such as dates or scores, from an
// https address, and only when it is another than the last time. The request
// tells nothing about who asks.
package download

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// mostWait is the longest wait a server's Retry-After is taken for.
const mostWait = 24 * time.Hour

// From is where a list is.
type From struct {
	Address string
	// CAFile has the certificate authorities the address is trusted by,
	// besides the system's.
	CAFile string
	Accept string // the media type, "" for any
	// ETag is of the list as it was read last, "" to read it anyway.
	ETag string
}

// Later is a failure of a server that asked to be left alone for Wait.
type Later struct {
	Wait time.Duration
	Err  error
}

func (l *Later) Error() string { return l.Err.Error() }
func (l *Later) Unwrap() error { return l.Err }

// CheckAddress says what is wrong with an address people configured.
func CheckAddress(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("an https address without a password in it")
	}
	return nil
}

// Read gives the list to read and answers its ETag. changed is false, and
// read isn't called, when it is still the one of from.ETag. read limits what
// it takes itself.
func Read(ctx context.Context, from From, read func(io.Reader) error) (etag string, changed bool, err error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	if from.CAFile != "" {
		pem, err := os.ReadFile(from.CAFile)
		if err != nil {
			return "", false, fmt.Errorf("caFile: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return "", false, errors.New("caFile has no certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	hc := &http.Client{Transport: logs.Transport(tr), CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.Scheme != "https" {
			return errors.New("redirected too often, or to a page without TLS")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from.Address, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("User-Agent", "kigumi")
	if from.Accept != "" {
		req.Header.Set("Accept", from.Accept)
	}
	if from.ETag != "" {
		req.Header.Set("If-None-Match", from.ETag)
	}
	res, err := hc.Do(req)
	if err != nil {
		return "", false, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotModified && from.ETag != "":
		return from.ETag, false, nil
	case res.StatusCode != http.StatusOK:
		err := fmt.Errorf("%s answered %s", from.Address, res.Status)
		if n, e := strconv.Atoi(res.Header.Get("Retry-After")); e == nil && n > 0 {
			return "", false, &Later{min(time.Duration(min(n, 86400))*time.Second, mostWait), err}
		}
		return "", false, err
	}
	if etag = res.Header.Get("ETag"); len(etag) > 200 {
		etag = ""
	}
	return etag, true, read(res.Body)
}
