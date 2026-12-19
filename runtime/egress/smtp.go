package egress

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"slices"
	"strings"
	"time"
)

// SMTP is the prod mail transport: one SMTP server, reached through the
// public-address dial guard unless Dial says otherwise. The connection
// upgrades with STARTTLS when the server offers it. Message.Credential is the
// password for Username (plain auth, which net/smtp refuses without TLS
// except to localhost).
type SMTP struct {
	// Addr is host:port of the server.
	Addr string
	// Username authenticates when the message carries a credential.
	Username string
	// Dial connects; nil dials through GuardedDialer. Tests set it.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Now stamps the Date header. Default time.Now.
	Now func() time.Time
}

var _ MailSender = (*SMTP)(nil)

// Host is the server's name.
func (s *SMTP) Host() string {
	h, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return s.Addr
	}
	return h
}

// Deliver sends one message to every recipient. The message was validated by
// Send already.
func (s *SMTP) Deliver(ctx context.Context, m Message) error {
	dial := s.Dial
	if dial == nil {
		dial = GuardedDialer().DialContext
	}
	conn, err := dial(ctx, "tcp", s.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(DefaultRequestTimeout))
	}
	host := s.Host()
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if m.Credential != "" && s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, m.Credential, host)); err != nil {
			return err
		}
	}
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return err
	}
	if err := c.Mail(from.Address); err != nil {
		return err
	}
	for _, list := range [][]string{m.To, m.Cc, m.Bcc} {
		for _, a := range list {
			pa, err := mail.ParseAddress(a)
			if err != nil {
				return err
			}
			if err := c.Rcpt(pa.Address); err != nil {
				return err
			}
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	body, err := s.render(m)
	if err != nil {
		return err
	}
	if _, err := w.Write(body); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// render writes the RFC 5322 message. Bcc recipients are in the envelope only.
func (s *SMTP) render(m Message) ([]byte, error) {
	now := s.Now
	if now == nil {
		now = time.Now
	}
	id := make([]byte, 12)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	hdr := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	hdr("From", m.From)
	hdr("To", strings.Join(m.To, ", "))
	if len(m.Cc) > 0 {
		hdr("Cc", strings.Join(m.Cc, ", "))
	}
	if m.ReplyTo != "" {
		hdr("Reply-To", m.ReplyTo)
	}
	hdr("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	hdr("Date", now().UTC().Format(time.RFC1123Z))
	hdr("Message-Id", "<"+hex.EncodeToString(id)+"@"+s.Host()+">")
	hdr("MIME-Version", "1.0")
	keys := make([]string, 0, len(m.Headers))
	for k := range m.Headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		switch ck := textproto.CanonicalMIMEHeaderKey(k); ck {
		case "From", "To", "Cc", "Bcc", "Subject", "Date", "Message-Id", "Mime-Version", "Content-Type", "Reply-To":
			continue // the transport owns these
		default:
			hdr(ck, m.Headers[k])
		}
	}
	text, html := m.Text, m.HTML
	switch {
	case html == "":
		hdr("Content-Type", `text/plain; charset="utf-8"`)
		b.WriteString("\r\n" + crlf(text))
	case text == "":
		hdr("Content-Type", `text/html; charset="utf-8"`)
		b.WriteString("\r\n" + crlf(html))
	default:
		mw := multipart.NewWriter(&b)
		hdr("Content-Type", "multipart/alternative; boundary="+mw.Boundary())
		b.WriteString("\r\n")
		for _, p := range []struct{ typ, body string }{{"text/plain", text}, {"text/html", html}} {
			pw, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {p.typ + `; charset="utf-8"`}})
			if err != nil {
				return nil, err
			}
			if _, err := pw.Write([]byte(crlf(p.body))); err != nil {
				return nil, err
			}
		}
		if err := mw.Close(); err != nil {
			return nil, err
		}
	}
	if b.Len() == 0 {
		return nil, errors.New("empty message")
	}
	return b.Bytes(), nil
}

func crlf(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}
