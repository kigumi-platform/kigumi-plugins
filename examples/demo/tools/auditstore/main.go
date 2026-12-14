// Command auditstore is the demo's stand-in for the places audit sinks keep
// core's audit log: an HTTP endpoint taking JSON lines (audit-sink-http), a
// syslog server over TCP (audit-sink-syslog) and an S3 bucket with Object
// Lock (audit-sink-s3). It writes what each gets under --dir: http.jsonl,
// syslog.log, and s3/<object name> with s3/<object name>.lock holding the
// lock asked for. Demo only: plain HTTP and TCP, loopback only, no
// signatures checked.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

func main() {
	dir := flag.String("dir", "data/auditstore", "where to write what arrives")
	httpAddr := flag.String("http", "127.0.0.1:8094", "address of the JSON lines endpoint, POST /audit")
	syslogAddr := flag.String("syslog", "127.0.0.1:8095", "address of the syslog server (TCP, octet counting)")
	s3Addr := flag.String("s3", "127.0.0.1:8096", "address of the S3 endpoint (path style)")
	bucket := flag.String("bucket", "kigumi-audit", "the S3 bucket, with Object Lock on")
	flag.Parse()
	if err := os.MkdirAll(filepath.Join(*dir, "s3"), 0o700); err != nil {
		log.Fatal(err)
	}
	var mu sync.Mutex
	appendTo := func(name string, b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		f, err := os.OpenFile(filepath.Join(*dir, name), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(b)
		return err
	}

	go func() {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /audit", func(w http.ResponseWriter, r *http.Request) {
			b, err := io.ReadAll(r.Body)
			if err == nil {
				err = appendTo("http.jsonl", b)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			log.Printf("http: %d events", strings.Count(string(b), "\n"))
			w.WriteHeader(http.StatusNoContent)
		})
		log.Fatal(http.ListenAndServe(*httpAddr, mux))
	}()

	go func() {
		ln, err := net.Listen("tcp", *syslogAddr)
		if err != nil {
			log.Fatal(err)
		}
		for {
			c, err := ln.Accept()
			if err != nil {
				log.Fatal(err)
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					n, err := r.ReadString(' ')
					if err != nil {
						return
					}
					size, err := strconv.Atoi(strings.TrimSpace(n))
					if err != nil || size <= 0 || size > 16<<20 {
						log.Printf("syslog: bad frame length %q", n)
						return
					}
					msg := make([]byte, size)
					if _, err := io.ReadFull(r, msg); err != nil {
						return
					}
					if err := appendTo("syslog.log", append(msg, '\n')); err != nil {
						log.Printf("syslog: %v", err)
						return
					}
				}
			}()
		}
	}()

	s3err := func(w http.ResponseWriter, code int, s3code string) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(code)
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, s3code, s3code)
	}
	root := filepath.Join(*dir, "s3")
	log.Fatal(http.ListenAndServe(*s3Addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if b != *bucket {
			s3err(w, http.StatusNotFound, "NoSuchBucket")
			return
		}
		path := filepath.Join(root, filepath.FromSlash(key))
		if key != "" && !strings.HasPrefix(path, root+string(filepath.Separator)) {
			s3err(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		switch {
		case key == "" && r.Method == http.MethodHead:
		case key == "" && r.Method == http.MethodGet && r.URL.Query().Has("object-lock"):
			fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`)
		case r.Method == http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				s3err(w, http.StatusBadRequest, "IncompleteBody")
				return
			}
			if r.Header.Get("X-Amz-Decoded-Content-Length") != "" {
				body = unchunk(body)
			}
			if _, err := os.Stat(path + ".lock"); err == nil {
				// A locked object is never replaced; S3 keeps a new version.
				path += ".v" + strconv.Itoa(len(body))
			}
			os.MkdirAll(filepath.Dir(path), 0o700)
			if err := os.WriteFile(path, body, 0o600); err != nil {
				s3err(w, http.StatusInternalServerError, "InternalError")
				return
			}
			if m := r.Header.Get("X-Amz-Object-Lock-Mode"); m != "" {
				os.WriteFile(path+".lock", []byte(m+" until "+r.Header.Get("X-Amz-Object-Lock-Retain-Until-Date")+"\n"), 0o600)
			}
			log.Printf("s3: put %s (%d bytes)", key, len(body))
			w.Header().Set("ETag", `"demo"`)
		case r.Method == http.MethodHead:
			st, err := os.Stat(path)
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
			w.Header().Set("ETag", `"demo"`)
			w.Header().Set("Last-Modified", st.ModTime().UTC().Format(http.TimeFormat))
		default:
			s3err(w, http.StatusNotImplemented, "NotImplemented")
		}
	})))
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
		n, err := strconv.ParseInt(sizeHex, 16, 64)
		if err != nil || n == 0 || int64(len(rest)) < n {
			break
		}
		out = append(out, rest[:n]...)
		b = []byte(strings.TrimPrefix(rest[n:], "\r\n"))
	}
	return out
}
