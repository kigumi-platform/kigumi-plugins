package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
)

// The formats the plugin sends in.
const (
	formatJSONLines = "jsonl"
	formatSplunk    = "splunk-hec"
	formatElastic   = "elastic-bulk"
	formatDatadog   = "datadog"
)

var formats = []string{formatJSONLines, formatSplunk, formatElastic, formatDatadog}

var configSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"url"},
	"properties": map[string]any{
		"url": map[string]any{"type": "string", "format": "uri",
			"description": "Where events are posted: https, or http to a loopback address only. For splunk-hec the collector's /services/collector/event, for elastic-bulk the cluster's /_bulk, for datadog the intake's /api/v2/logs"},
		"format": map[string]any{"type": "string", "enum": formats, "default": formatJSONLines,
			"description": "jsonl: one event per line (application/x-ndjson); splunk-hec: Splunk HTTP Event Collector; elastic-bulk: Elasticsearch or OpenSearch _bulk, each event created once by its id; datadog: Datadog logs intake"},
		"tokenFile": map[string]any{"type": "string",
			"description": "A file holding the credential, such as a mounted secret, read for each send so a new one takes effect without a restart. Sent as Authorization: Bearer (jsonl), Splunk (splunk-hec), ApiKey (elastic-bulk) or DD-API-KEY (datadog). Unset, none is sent"},
		"index": map[string]any{"type": "string",
			"description": "The index: for elastic-bulk the one events go in (default kigumi-audit), for splunk-hec one the token may write to (default the token's)"},
		"service": map[string]any{"type": "string", "default": "kigumi",
			"description": "For splunk-hec the source, for datadog the service, events are filed under"},
		"schema": auditsink.SchemaOption,
		"caFile": map[string]any{"type": "string",
			"description": "A PEM file of the certificate authorities to trust for the endpoint, such as a private CA; default the system's"},
		"timeoutSeconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 120, "default": 30,
			"description": "How long a send may take"},
	},
}

type config struct {
	URL            string `json:"url"`
	Format         string `json:"format"`
	TokenFile      string `json:"tokenFile"`
	Index          string `json:"index"`
	Service        string `json:"service"`
	Schema         string `json:"schema"`
	CAFile         string `json:"caFile"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
}

func configure(raw []byte) (auditsink.Keeper, error) {
	c := config{Format: formatJSONLines, Service: "kigumi", Schema: auditsink.SchemaKigumi, TimeoutSeconds: 30}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	u, err := url.Parse(c.URL)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return nil, fmt.Errorf("invalid config: url %q is not an http(s) URL", c.URL)
	case u.Scheme == "http" && !loopback(u.Hostname()):
		return nil, errors.New("invalid config: url must be https: audit events and the credential would cross the network in the clear")
	case u.User != nil:
		return nil, errors.New("invalid config: url must not hold credentials; use tokenFile")
	case !contains(formats, c.Format):
		return nil, fmt.Errorf("invalid config: format %q is not one of %s", c.Format, strings.Join(formats, ", "))
	case c.TimeoutSeconds < 1 || c.TimeoutSeconds > 120:
		return nil, errors.New("invalid config: timeoutSeconds is 1 to 120")
	case auditsink.CheckSchema(c.Schema) != nil:
		return nil, fmt.Errorf("invalid config: %w", auditsink.CheckSchema(c.Schema))
	}
	if c.Index == "" && c.Format == formatElastic {
		c.Index = "kigumi-audit"
	}
	if c.TokenFile != "" {
		if _, err := readToken(c.TokenFile); err != nil {
			return nil, fmt.Errorf("invalid config: tokenFile: %w", err)
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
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
	client := &http.Client{Transport: tr, Timeout: time.Duration(c.TimeoutSeconds) * time.Second,
		// A redirect would carry the credential elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &sink{cfg: c, url: u, client: client}, nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func readToken(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(b))
	if t == "" || strings.ContainsAny(t, "\r\n") {
		return "", errors.New("the file must hold one non-empty line")
	}
	return t, nil
}

type sink struct {
	cfg    config
	url    *url.URL
	client *http.Client
}

func (s *sink) Close() error { s.client.CloseIdleConnections(); return nil }

// Check dials the endpoint: the formats have no request that is safe to
// send without writing.
func (s *sink) Check(ctx context.Context) error {
	port := s.url.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[s.url.Scheme]
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(s.url.Hostname(), port))
	if err != nil {
		return err
	}
	return conn.Close()
}

// Keep posts b in the configured format; any answer but 2xx, or a 2xx
// whose body says some events were not taken, is an error.
func (s *sink) Keep(ctx context.Context, b auditsink.Batch) error {
	body, ctype, err := s.encode(b)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("User-Agent", defaultPluginName+"/"+buildinfo.Version())
	if s.cfg.TokenFile != "" {
		tok, err := readToken(s.cfg.TokenFile)
		if err != nil {
			return fmt.Errorf("tokenFile: %w", err)
		}
		switch s.cfg.Format {
		case formatSplunk:
			req.Header.Set("Authorization", "Splunk "+tok)
		case formatElastic:
			req.Header.Set("Authorization", "ApiKey "+tok)
		case formatDatadog:
			req.Header.Set("DD-API-KEY", tok)
		default:
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("post to %s: %w", s.url.Host, errors.Unwrap(err))
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s answered %s: %s", s.url.Host, resp.Status, snippet(answer))
	}
	switch s.cfg.Format {
	case formatElastic:
		return bulkErrors(answer)
	case formatSplunk:
		var a struct {
			Code *int   `json:"code"`
			Text string `json:"text"`
		}
		if json.Unmarshal(answer, &a) == nil && a.Code != nil && *a.Code != 0 {
			return fmt.Errorf("the collector answered code %d: %s", *a.Code, a.Text)
		}
	}
	return nil
}

// snippet is the start of an answer, for an error: services answer with
// what went wrong, never with what was sent.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// bulkErrors is the error of a _bulk answer with failed items. An event
// created before (409, as when core sends it again) is not one.
func bulkErrors(answer []byte) error {
	var a struct {
		Errors bool `json:"errors"`
		Items  []map[string]struct {
			ID     string          `json:"_id"`
			Status int             `json:"status"`
			Error  json.RawMessage `json:"error"`
		} `json:"items"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return fmt.Errorf("not a _bulk answer: %v", err)
	}
	if !a.Errors {
		return nil
	}
	failed, first := 0, ""
	for _, item := range a.Items {
		for _, r := range item {
			if r.Status >= 300 && r.Status != http.StatusConflict {
				failed++
				if first == "" {
					first = fmt.Sprintf("%s: %d %s", r.ID, r.Status, snippet(r.Error))
				}
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d events not indexed, first %s", failed, first)
	}
	return nil
}

// encode makes b the body of a request in the configured format.
func (s *sink) encode(b auditsink.Batch) ([]byte, string, error) {
	var buf bytes.Buffer
	heads := b.Heads()
	events, err := b.As(s.cfg.Schema)
	if err != nil {
		return nil, "", err
	}
	switch s.cfg.Format {
	case formatSplunk:
		sourcetype := "kigumi:audit"
		if s.cfg.Schema == auditsink.SchemaOCSF {
			sourcetype = "kigumi:audit:ocsf"
		}
		for i, raw := range events {
			e := map[string]any{"time": float64(heads[i].Time.UnixMilli()) / 1000, "host": b.Instance,
				"source": s.cfg.Service, "sourcetype": sourcetype, "event": raw}
			if s.cfg.Index != "" {
				e["index"] = s.cfg.Index
			}
			json.NewEncoder(&buf).Encode(e)
		}
		return buf.Bytes(), "application/json", nil
	case formatElastic:
		for i, raw := range events {
			json.NewEncoder(&buf).Encode(map[string]any{"create": map[string]string{"_index": s.cfg.Index, "_id": heads[i].ID}})
			buf.Write(raw)
			buf.WriteByte('\n')
		}
		return buf.Bytes(), "application/x-ndjson", nil
	case formatDatadog:
		entries := make([]map[string]any, len(events))
		for i, raw := range events {
			entries[i] = map[string]any{"ddsource": "kigumi", "service": s.cfg.Service, "hostname": b.Instance,
				"ddtags": "audit_type:" + heads[i].Type + ",outcome:" + heads[i].Outcome, "message": string(raw)}
		}
		json.NewEncoder(&buf).Encode(entries)
		return buf.Bytes(), "application/json", nil
	default:
		for _, raw := range events {
			buf.Write(raw)
			buf.WriteByte('\n')
		}
		return buf.Bytes(), "application/x-ndjson", nil
	}
}
