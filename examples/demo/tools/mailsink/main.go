// Command mailsink is the demo's mail server: it takes any email over SMTP
// and sends it nowhere, logging who it was from and to, so notify-email's
// deliveries succeed without a real mail server. What was sent and how it
// went is on kigumi's Notifications → Deliveries page. Demo only: no TLS,
// no authentication, loopback only.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/mail"
	"strings"
	"sync/atomic"
	"time"
)

var count atomic.Int64

func main() {
	addr := flag.String("smtp", "127.0.0.1:1025", "address to take SMTP on")
	flag.Parse()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("SMTP on %s", *addr)
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go serve(c)
	}
}

// serve speaks just enough SMTP for a client that sends one email at a
// time: EHLO, MAIL, RCPT, DATA, RSET, NOOP, QUIT.
func serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Minute))
	r := bufio.NewReader(io.LimitReader(c, 10<<20))
	say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
	say("220 mailsink ESMTP")
	var from string
	var to []string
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
			from, to = strings.Trim(line[10:], " <>"), nil
			say("250 OK")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			to = append(to, strings.Trim(line[8:], " <>"))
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
			subject := ""
			if msg, err := mail.ReadMessage(strings.NewReader(b.String())); err == nil {
				subject, _ = new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
			}
			n := count.Add(1)
			log.Printf("email %d from %s to %s: %s", n, from, strings.Join(to, ", "), subject)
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
