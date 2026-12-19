package egress_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
)

func recordOf(t *testing.T, s *capture.Store) (capture.Request, string) {
	t.Helper()
	items := list(t, s, capture.KindRequest)
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	got, err := s.Get(context.Background(), items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got.Request)
	return *got.Request, string(raw)
}

func TestMultipartFieldsAreRedactedByNameAndFilesReducedToMetadata(t *testing.T) {
	e, store := newEgress(t, egress.Config{})
	pw, fileData := "hunter-"+"two", "FILE-"+"BYTES-"+"s3cr3t"
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("user", "ann")
	_ = mw.WriteField("password", pw)
	_ = mw.WriteField("api_token", "tok-"+"77")
	fw, _ := mw.CreateFormFile("avatar", "me.png")
	_, _ = io.WriteString(fw, fileData)
	_ = mw.Close()
	_, err := e.Do(context.Background(), "draft", egress.Request{
		Method: "POST", URL: "https://api.example.test/upload",
		Header: http.Header{"Content-Type": {mw.FormDataContentType()}}, Body: buf.Bytes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, raw := recordOf(t, store)
	for _, leak := range []string{pw, "tok-" + "77", fileData} {
		if strings.Contains(raw, leak) {
			t.Fatalf("%q leaked into the record: %s", leak, raw)
		}
	}
	for _, want := range []string{"user", "ann", "avatar", "application/octet-stream", "[redacted]"} {
		if !strings.Contains(rec.Body, want) {
			t.Fatalf("body %q lacks %q", rec.Body, want)
		}
	}
	if rec.BodySize != buf.Len() || strings.Contains(raw, "not stored") {
		t.Fatalf("record = %s", raw)
	}
}

func TestBodiesThatCannotBeRedactedAreNotStored(t *testing.T) {
	secret := "pass-" + "word-" + "value"
	cases := map[string]struct{ ctype, body string }{
		"invalid JSON":          {"application/json", `{"password":"` + secret + `",}`},
		"JSON with trailing":    {"application/json", `{"a":1} password=` + secret},
		"broken multipart":      {"multipart/form-data; boundary=zz", "password=" + secret},
		"unterminated part":     {"multipart/form-data; boundary=zz", "--zz\r\nContent-Disposition: form-data; name=\"password\"\r\n\r\n" + secret},
		"unknown type":          {"application/x-custom", "password=" + secret},
		"plain text":            {"text/plain", "password=" + secret},
		"no type, not JSON":     {"", "password=" + secret},
		"binary":                {"application/json", "\xff\xfe" + secret},
		"multipart no boundary": {"multipart/form-data", "password=" + secret},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, store := newEgress(t, egress.Config{})
			hdr := http.Header{}
			if c.ctype != "" {
				hdr.Set("Content-Type", c.ctype)
			}
			if _, err := e.Do(context.Background(), "draft", egress.Request{Method: "POST", URL: "https://api.example.test/", Header: hdr, Body: []byte(c.body)}); err != nil {
				t.Fatal(err)
			}
			rec, raw := recordOf(t, store)
			if strings.Contains(raw, secret) || rec.Body != "" {
				t.Fatalf("the body was stored: %s", raw)
			}
			if rec.BodySize != len(c.body) || !strings.Contains(raw, "not stored: could not redact") {
				t.Fatalf("record = %s", raw)
			}
		})
	}
}

func TestDialExceptionIsBoundToTheRequestedLiteralIP(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(204) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	// "localhost" is a name that resolves to loopback. The allowlist holds a
	// literal loopback entry and the name; the literal's exception must not
	// let the name reach the same address.
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	e, err := egress.New(egress.Config{Store: store, AllowHosts: []string{u.Host, "localhost:" + u.Port()}})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: "http://localhost:" + u.Port() + "/"}); err == nil {
		t.Fatalf("a name resolving to loopback was reached: %+v", resp)
	}
	if hits.Load() != 0 {
		t.Fatalf("the server saw %d requests through a name", hits.Load())
	}
	// The literal itself, with its port, is still allowed.
	if resp, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: srv.URL + "/"}); err != nil || resp.Status != 204 {
		t.Fatalf("literal = %+v, %v", resp, err)
	}
	// A literal on another port is not on the allowlist: captured, not sent.
	other, err := egress.New(egress.Config{Store: store, AllowHosts: []string{"127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := other.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: srv.URL + "/"}); err != nil || !resp.Captured {
		t.Fatalf("another port = %+v, %v", resp, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d", hits.Load())
	}
}

func TestTransportDoesNotLetTheEnclosingClientFollowRedirects(t *testing.T) {
	var second atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/second" {
			second.Add(1)
			return
		}
		w.Header().Set("Refresh", "0; url=/second")
		http.Redirect(w, r, "/second", http.StatusFound)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	e, store := newEgress(t, egress.Config{AllowHosts: []string{u.Host}, Transport: http.DefaultTransport})
	client := &http.Client{Transport: e.Transport("draft", "app:frontend")}
	resp, err := client.Get(srv.URL + "/first")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "" || resp.Header.Get("Refresh") != "" {
		t.Fatalf("status=%d header=%v", resp.StatusCode, resp.Header)
	}
	if second.Load() != 0 {
		t.Fatalf("the client followed the redirect: %d requests to /second", second.Load())
	}
	rec, _ := recordOf(t, store)
	if rec.Outcome != capture.OutcomePassed || rec.Status != http.StatusFound {
		t.Fatalf("record = %+v", rec)
	}
}
