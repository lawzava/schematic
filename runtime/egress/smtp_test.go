package egress_test

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/egress"
)

// fakeSMTP speaks just enough SMTP to take one message. It reports the
// transcript of what the client sent.
func fakeSMTP(t *testing.T) (addr string, done <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan string, 1)
	go func() {
		defer ln.Close()
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		var log strings.Builder
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 fake ESMTP")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				break
			}
			log.WriteString(line)
			up := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(up, "EHLO"):
				c.Write([]byte("250-fake\r\n250 AUTH PLAIN\r\n"))
			case strings.HasPrefix(up, "AUTH"):
				say("235 ok")
			case strings.HasPrefix(up, "DATA"):
				say("354 go")
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						break
					}
					log.WriteString(l)
					if l == ".\r\n" {
						break
					}
				}
				say("250 queued")
			case strings.HasPrefix(up, "QUIT"):
				say("221 bye")
				out <- log.String()
				return
			default:
				say("250 ok")
			}
		}
		out <- log.String()
	}()
	return ln.Addr().String(), out
}

func TestSMTPDeliversToEveryRecipientWithoutLeakingBcc(t *testing.T) {
	addr, done := fakeSMTP(t)
	s := &egress.SMTP{Addr: addr, Username: "apikey", Now: func() time.Time { return time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC) },
		Dial: func(ctx context.Context, network, a string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, a)
		}}
	err := s.Deliver(context.Background(), egress.Message{
		From: "App <app@example.test>", To: []string{"ann@example.test"}, Cc: []string{"cc@example.test"}, Bcc: []string{"hidden@example.test"},
		Subject: "Hello", Text: "hi", HTML: "<p>hi</p>", Credential: "pw-" + "123",
	})
	if err != nil {
		t.Fatal(err)
	}
	log := <-done
	for _, want := range []string{"MAIL FROM:<app@example.test>", "RCPT TO:<ann@example.test>", "RCPT TO:<cc@example.test>", "RCPT TO:<hidden@example.test>", "Subject: Hello", "multipart/alternative"} {
		if !strings.Contains(log, want) {
			t.Errorf("transcript lacks %q:\n%s", want, log)
		}
	}
	if i := strings.Index(log, "DATA"); i < 0 || strings.Contains(log[i:], "hidden@example.test") {
		t.Errorf("the Bcc recipient is in the message headers:\n%s", log)
	}
}

func TestSMTPRefusesPrivateAddressesByDefault(t *testing.T) {
	addr, _ := fakeSMTP(t)
	s := &egress.SMTP{Addr: addr}
	err := s.Deliver(context.Background(), egress.Message{From: "app@example.test", To: []string{"ann@example.test"}, Subject: "s", Text: "t"})
	if err == nil || !strings.Contains(err.Error(), "not public") {
		t.Fatalf("err = %v, want a refusal for a non-public address", err)
	}
}
