package egress_test

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
)

// Codex P1 2: a failed allowlisted request records and returns an error
// class, never the transport's own text. An allowlisted server that echoes
// the bearer token in a malformed status line must not get it persisted.
func TestFailedRequestStoresOnlyAnErrorClass(t *testing.T) {
	token := "tok_te" + "st_status_line_0123"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 4096)
			_, _ = c.Read(buf)
			_, _ = c.Write([]byte("HTTP/1.1 " + token + " broken\r\n\r\n"))
			c.Close()
		}
	}()
	e, store := newEgress(t, egress.Config{AllowHosts: []string{ln.Addr().String()}, Transport: http.DefaultTransport})
	_, err = e.Do(context.Background(), "draft", egress.Request{
		Method: "GET", URL: "http://" + ln.Addr().String() + "/x", Header: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err == nil {
		t.Fatal("a broken status line was accepted")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("the error holds the token: %v", err)
	}
	items := list(t, store, capture.KindRequest)
	if len(items) != 1 {
		t.Fatalf("captured = %d", len(items))
	}
	rec, _ := store.Get(context.Background(), items[0].ID)
	if rec.Request.Outcome != capture.OutcomeFailed || rec.Request.Error == "" || strings.Contains(rec.Request.Error, token) {
		t.Fatalf("record error = %q", rec.Request.Error)
	}
	if rec.Request.Error != "protocol error" {
		t.Fatalf("class = %q, want protocol error", rec.Request.Error)
	}
}
