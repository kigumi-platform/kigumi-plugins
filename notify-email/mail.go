package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

var severityWord = map[string]string{"warning": "Warning", "danger": "Urgent"}

// clean makes s one line of text: no control characters, which in a
// header would start another.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s))
}

// message is the email for a delivery, as a person reads it: who from
// and to, the subject and the text. Plain text, never markup.
type message struct {
	From, To *mail.Address
	Subject  string
	Text     string
}

// write words the email for d: the subject its title, the text its body,
// link and why it came.
func write(c *config, to *mail.Address, d *delivery) message {
	n := &d.Notification
	subject := clean(n.Title)
	if w := severityWord[n.Severity]; w != "" {
		subject = w + ": " + subject
	}
	if c.SubjectPrefix != "" {
		subject = c.SubjectPrefix + " " + subject
	}
	var text strings.Builder
	text.WriteString(clean(n.Title) + "\n")
	if n.Body != "" {
		text.WriteString("\n" + strings.TrimSpace(n.Body) + "\n")
	}
	if n.URL != "" {
		text.WriteString("\nOpen it in kigumi: " + n.URL + "\n")
	}
	text.WriteString("\n-- \n")
	about := cmpOr(clean(n.TopicTitle), clean(n.Topic))
	switch {
	case n.Reason.Type == "group":
		fmt.Fprintf(&text, "%s, from %s, sent to the group %s.\n", about, clean(n.Plugin), refName(n.Reason.Ref))
	default:
		fmt.Fprintf(&text, "%s, from %s, sent to you.\n", about, clean(n.Plugin))
	}
	if n.Required {
		text.WriteString("Everyone it is about gets this; it cannot be turned off.\n")
	} else {
		text.WriteString("Choose what reaches you, and how, under Notifications in kigumi.\n")
	}
	return message{From: c.From, To: to, Subject: subject, Text: text.String()}
}

// compose encodes the email for d for sending. The Message-ID is the
// delivery's, so a mail client shows a delivery sent twice once.
func compose(c *config, to *mail.Address, d *delivery, now time.Time) []byte {
	m := write(c, to, d)
	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	header("From", m.From.String())
	header("To", m.To.String())
	header("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	header("Date", now.Format(time.RFC1123Z))
	_, domain, _ := strings.Cut(c.From.Address, "@")
	header("Message-ID", "<"+d.ID+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	// Not from a person: out-of-office replies and the like stay away.
	header("Auto-Submitted", "auto-generated")
	header("X-Auto-Response-Suppress", "All")
	header("X-Kigumi-Topic", mime.QEncoding.Encode("utf-8", clean(d.Notification.Plugin+"/"+d.Notification.Topic)))
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	qp.Write([]byte(strings.ReplaceAll(m.Text, "\n", "\r\n")))
	qp.Close()
	return b.Bytes()
}

// display is an address as a person reads it: "Alice Ålund <alice@example.com>".
func display(a *mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	return a.Name + " <" + a.Address + ">"
}

// refName is a ref without its kind, and the default namespace.
func refName(ref string) string {
	_, name, _ := strings.Cut(clean(ref), ":")
	return strings.TrimPrefix(name, "default/")
}

// rejected is a mail server's refusal of the recipient or the message,
// which asking again would not change.
type rejected struct{ reply string }

func (e *rejected) Error() string { return "rejected: " + e.reply }

// send hands msg for to to the mail server and answers its reply. A 5xx
// to the recipient or the message is *rejected; anything else that fails
// (the server down, busy, a 4xx, a 5xx to the sign-in, which is our
// configuration) is worth trying again.
func send(ctx context.Context, c *config, to string, msg []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	tlsConfig := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
	dialer := &net.Dialer{}
	var conn net.Conn
	var err error
	if c.TLS == tlsImplicit {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsConfig}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return "", err
	}
	defer cl.Close()
	if c.TLS == tlsStartTLS {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return "", errors.New("the mail server does not offer STARTTLS (set smtp.tls)")
		}
		if err := cl.StartTLS(tlsConfig); err != nil {
			return "", fmt.Errorf("STARTTLS: %w", err)
		}
	}
	if c.Username != "" {
		if err := cl.Auth(smtp.PlainAuth("", c.Username, c.password, c.Host)); err != nil {
			return "", fmt.Errorf("signing in: %w", err)
		}
	}
	if err := cl.Mail(c.From.Address); err != nil {
		return "", fmt.Errorf("MAIL FROM: %w", err)
	}
	if err := cl.Rcpt(to); err != nil {
		return "", refused(err)
	}
	// DATA by hand, to keep the server's reply (such as "queued as ...")
	// for the delivery record.
	id, err := cl.Text.Cmd("DATA")
	if err != nil {
		return "", err
	}
	cl.Text.StartResponse(id)
	_, _, err = cl.Text.ReadResponse(354)
	cl.Text.EndResponse(id)
	if err != nil {
		return "", refused(err)
	}
	w := cl.Text.DotWriter()
	if _, err := w.Write(msg); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	code, reply, err := cl.Text.ReadResponse(250)
	if err != nil {
		return "", refused(err)
	}
	cl.Quit()
	return fmt.Sprintf("%d %s", code, reply), nil
}

// refused turns a permanent SMTP error into *rejected.
func refused(err error) error {
	var te *textproto.Error
	if errors.As(err, &te) && te.Code >= 500 {
		return &rejected{fmt.Sprintf("%d %s", te.Code, te.Msg)}
	}
	return err
}
