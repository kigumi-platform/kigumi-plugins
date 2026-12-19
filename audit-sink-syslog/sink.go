package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
)

const (
	transportTLS = "tls"
	transportTCP = "tcp"
)

// facilities are RFC 5424's names for its facility numbers.
var facilities = map[string]int{
	"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5, "lpr": 6, "news": 7, "uucp": 8, "cron": 9,
	"authpriv": 10, "ftp": 11, "ntp": 12, "audit": 13, "alert": 14, "clock": 15,
	"local0": 16, "local1": 17, "local2": 18, "local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23,
}

// severities map an event's severity to syslog's: the more severe, the
// lower.
var severities = map[string]int{"info": 6, "low": 5, "medium": 4, "high": 3, "critical": 2}

var configSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"address"},
	"properties": map[string]any{
		"address": map[string]any{"type": "string", "description": "The syslog server, host:port, such as logs.example.com:6514"},
		"transport": map[string]any{"type": "string", "enum": []string{transportTLS, transportTCP}, "default": transportTLS,
			"description": "tls (RFC 5425), or tcp to a loopback address only, such as a relay on the same host. UDP is not offered: it loses messages without saying so"},
		"caFile":     map[string]any{"type": "string", "description": "A PEM file of the certificate authorities to trust for the server; default the system's"},
		"certFile":   map[string]any{"type": "string", "description": "A PEM client certificate, for a server that asks for one (mutual TLS); with keyFile"},
		"keyFile":    map[string]any{"type": "string", "description": "The PEM key of certFile, such as a mounted secret"},
		"serverName": map[string]any{"type": "string", "description": "The name the server's certificate must hold; default the host of address"},
		"facility": map[string]any{"type": "string", "default": "audit",
			"description": "The syslog facility, by name: audit (13, default), authpriv, local0 to local7, or another of RFC 5424's"},
		"appName": map[string]any{"type": "string", "default": "kigumi", "description": "APP-NAME of the messages, at most 48 printable characters"},
		"schema":  auditsink.SchemaOption,
		"timeoutSeconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 120, "default": 30,
			"description": "How long connecting and sending a batch may take"},
	},
}

type config struct {
	Address        string `json:"address"`
	Transport      string `json:"transport"`
	CAFile         string `json:"caFile"`
	CertFile       string `json:"certFile"`
	KeyFile        string `json:"keyFile"`
	ServerName     string `json:"serverName"`
	Facility       string `json:"facility"`
	AppName        string `json:"appName"`
	Schema         string `json:"schema"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
}

func configure(raw []byte) (auditsink.Keeper, error) {
	c := config{Transport: transportTLS, Facility: "audit", AppName: "kigumi", Schema: auditsink.SchemaKigumi, TimeoutSeconds: 30}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	host, port, err := net.SplitHostPort(c.Address)
	if err != nil || host == "" || port == "" {
		return nil, fmt.Errorf("invalid config: address %q is not host:port", c.Address)
	}
	facility, ok := facilities[c.Facility]
	switch {
	case c.Transport != transportTLS && c.Transport != transportTCP:
		return nil, fmt.Errorf("invalid config: transport %q is tls or tcp", c.Transport)
	case c.Transport == transportTCP && !loopback(host):
		return nil, errors.New("invalid config: transport tcp only to a loopback address: audit events would cross the network in the clear; use tls")
	case !ok:
		return nil, fmt.Errorf("invalid config: facility %q is not one of RFC 5424's names", c.Facility)
	case !printable(c.AppName, 48):
		return nil, errors.New("invalid config: appName is 1 to 48 printable characters")
	case (c.CertFile == "") != (c.KeyFile == ""):
		return nil, errors.New("invalid config: certFile and keyFile go together")
	case auditsink.CheckSchema(c.Schema) != nil:
		return nil, fmt.Errorf("invalid config: %w", auditsink.CheckSchema(c.Schema))
	case c.TimeoutSeconds < 1 || c.TimeoutSeconds > 120:
		return nil, errors.New("invalid config: timeoutSeconds is 1 to 120")
	}
	s := &sink{cfg: c, facility: facility, timeout: time.Duration(c.TimeoutSeconds) * time.Second}
	if c.Transport == transportTLS {
		tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.ServerName}
		if tc.ServerName == "" {
			tc.ServerName = host
		}
		if c.CAFile != "" {
			pem, err := os.ReadFile(c.CAFile)
			if err != nil {
				return nil, fmt.Errorf("invalid config: caFile: %w", err)
			}
			tc.RootCAs = x509.NewCertPool()
			if !tc.RootCAs.AppendCertsFromPEM(pem) {
				return nil, errors.New("invalid config: caFile holds no PEM certificate")
			}
		}
		if c.CertFile != "" {
			// Read at each connection, so a renewed certificate is used.
			if _, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile); err != nil {
				return nil, fmt.Errorf("invalid config: certFile and keyFile: %w", err)
			}
			tc.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
				return &cert, err
			}
		}
		s.tls = tc
	}
	return s, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// printable reports whether s is 1 to max of the printable US-ASCII
// characters RFC 5424 allows in its header fields.
func printable(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] > 126 {
			return false
		}
	}
	return true
}

// sink sends over one connection, made again after a failure.
type sink struct {
	cfg      config
	facility int
	timeout  time.Duration
	tls      *tls.Config

	mu   sync.Mutex
	conn net.Conn
}

// settle is how long a new connection is watched for the server refusing
// it, as a TLS 1.3 server that does not take the client's certificate
// says only after the handshake.
const settle = 300 * time.Millisecond

func (s *sink) dial(ctx context.Context) (net.Conn, error) {
	d := &net.Dialer{Timeout: s.timeout}
	var c net.Conn
	var err error
	if s.tls != nil {
		c, err = (&tls.Dialer{NetDialer: d, Config: s.tls}).DialContext(ctx, "tcp", s.cfg.Address)
	} else {
		c, err = d.DialContext(ctx, "tcp", s.cfg.Address)
	}
	if err != nil {
		return nil, err
	}
	if err := closed(c, settle); err != nil {
		c.Close()
		return nil, fmt.Errorf("the server closed the connection: %w", err)
	}
	return c, nil
}

// closed waits up to wait for the server to close c, or send anything: a
// syslog server never sends, so either means the connection is no good.
// nil means it is still open.
func closed(c net.Conn, wait time.Duration) error {
	c.SetReadDeadline(time.Now().Add(wait))
	defer c.SetReadDeadline(time.Time{})
	var b [1]byte
	n, err := c.Read(b[:])
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return nil
	}
	if err == nil && n > 0 {
		return errors.New("the server sent data")
	}
	return err
}

func (s *sink) Check(ctx context.Context) error {
	c, err := s.dial(ctx)
	if err != nil {
		return err
	}
	return c.Close()
}

func (s *sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
	return nil
}

// Keep writes b's events as RFC 5424 messages, framed by octet counting
// (RFC 5425, RFC 6587). Syslog over TCP has no acknowledgement: an event is
// taken once the server's TCP stack took it. On any failure the connection
// is dropped, and core sends the batch again on a new one.
func (s *sink) Keep(ctx context.Context, b auditsink.Batch) error {
	events, err := b.As(s.cfg.Schema)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	heads := b.Heads()
	for i, raw := range events {
		msg := s.message(b.Instance, heads[i], raw)
		buf.WriteString(strconv.Itoa(len(msg)))
		buf.WriteByte(' ')
		buf.Write(msg)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A connection the server closed since takes a write all the same, and
	// loses it: write only to one still open.
	if s.conn != nil && closed(s.conn, time.Millisecond) != nil {
		s.conn.Close()
		s.conn = nil
	}
	if s.conn == nil {
		c, err := s.dial(ctx)
		if err != nil {
			return err
		}
		s.conn = c
	}
	deadline := time.Now().Add(s.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	s.conn.SetWriteDeadline(deadline)
	if _, err := s.conn.Write(buf.Bytes()); err != nil {
		s.conn.Close()
		s.conn = nil
		return err
	}
	return nil
}

// message is one event as an RFC 5424 message: its time, the core
// instance as HOSTNAME, its type as MSGID, and the event, as core wrote it
// or as OCSF, as MSG.
func (s *sink) message(instance string, e auditsink.Event, raw []byte) []byte {
	sev, ok := severities[e.Severity]
	if !ok {
		sev = 5
	}
	msgid := e.Type
	if !printable(msgid, 32) {
		msgid = "-"
	}
	host := instance
	if !printable(host, 255) {
		host = "-"
	}
	var m bytes.Buffer
	fmt.Fprintf(&m, "<%d>1 %s %s %s - %s - ", s.facility*8+sev, e.Time.UTC().Format("2006-01-02T15:04:05.000000Z"), host, s.cfg.AppName, msgid)
	m.Write(raw)
	return m.Bytes()
}
