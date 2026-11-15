// Command mailsink is the demo's mail server: it takes any email over SMTP,
// sends it nowhere, keeps the newest in memory and shows them as plain text
// over HTTP, newest first, so notify-email's emails can be read without a
// real mail server. Demo only: no TLS, no authentication, loopback only.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"
)

const maxMessages = 200

type message struct {
	at   time.Time
	from string
	to   []string
	raw  string
}

var (
	mu       sync.Mutex
	messages []message // newest first
)

func main() {
	smtpAddr := flag.String("smtp", "127.0.0.1:1025", "address to take SMTP on")
	httpAddr := flag.String("http", "127.0.0.1:8025", "address to show the emails on")
	flag.Parse()
	ln, err := net.Listen("tcp", *smtpAddr)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				log.Fatal(err)
			}
			go serve(c)
		}
	}()
	http.HandleFunc("/", page)
	log.Printf("SMTP on %s, emails at http://%s", *smtpAddr, *httpAddr)
	log.Fatal(http.ListenAndServe(*httpAddr, nil))
}

// serve speaks just enough SMTP for a client that sends one email at a
// time: EHLO, MAIL, RCPT, DATA, RSET, NOOP, QUIT.
func serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Minute))
	r := bufio.NewReader(io.LimitReader(c, 10<<20))
	say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
	say("220 mailsink ESMTP")
	var m message
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			say("250 mailsink")
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			m = message{from: strings.Trim(line[10:], " <>")}
			say("250 OK")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			m.to = append(m.to, strings.Trim(line[8:], " <>"))
			say("250 OK")
		case cmd == "DATA":
			say("354 end with <CRLF>.<CRLF>")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			m.at, m.raw = time.Now(), b.String()
			mu.Lock()
			messages = append([]message{m}, messages[:min(len(messages), maxMessages-1)]...)
			n := len(messages)
			mu.Unlock()
			log.Printf("email from %s to %s", m.from, strings.Join(m.to, ", "))
			say(fmt.Sprintf("250 2.0.0 kept as message %d", n))
		case cmd == "RSET", cmd == "NOOP":
			say("250 OK")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("502 not here")
		}
	}
}

// page shows the emails, decoded, as text.
func page(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	list := append([]message(nil), messages...)
	mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Demo mail</title>
<style>body{font:15px/1.5 system-ui,sans-serif;max-width:52rem;margin:2rem auto;padding:0 1rem;color:#222;background:#fafafa}
article{background:#fff;border:1px solid #ddd;border-radius:8px;padding:1rem;margin:0 0 1rem}h2{font-size:1rem;margin:0 0 .25rem}
.meta{color:#666;font-size:.85rem}pre{white-space:pre-wrap;overflow-wrap:anywhere;font:14px/1.5 ui-monospace,monospace;margin:.75rem 0 0}</style>
<h1>Demo mail</h1><p class="meta">What notify-email sent, newest first; kept in memory until mailsink stops. Reload for new ones.</p>`)
	if len(list) == 0 {
		fmt.Fprint(w, `<p>No email yet.</p>`)
	}
	dec := new(mime.WordDecoder)
	for _, m := range list {
		subject, to, body := "(unreadable)", "", m.raw
		if msg, err := mail.ReadMessage(strings.NewReader(m.raw)); err == nil {
			subject, _ = dec.DecodeHeader(msg.Header.Get("Subject"))
			to, _ = dec.DecodeHeader(msg.Header.Get("To"))
			var rd io.Reader = msg.Body
			if strings.EqualFold(msg.Header.Get("Content-Transfer-Encoding"), "quoted-printable") {
				rd = quotedprintable.NewReader(rd)
			}
			b, _ := io.ReadAll(rd)
			body = strings.ReplaceAll(string(b), "\r\n", "\n")
		}
		fmt.Fprintf(w, `<article><h2>%s</h2><div class="meta">To %s · %s</div><pre>%s</pre></article>`,
			html.EscapeString(subject), html.EscapeString(to), m.at.Format("15:04:05"), html.EscapeString(body))
	}
}
