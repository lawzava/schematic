package egress_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
)

// failingTransport fails the test when anything tries to reach the network.
type failingTransport struct{ t *testing.T }

func (f failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("unexpected outbound request to %s", r.URL.Host)
	return nil, errors.New("no network in this test")
}

func newEgress(t *testing.T, cfg egress.Config) (*egress.Egress, *capture.Store) {
	t.Helper()
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg.Store = store
	if cfg.Transport == nil {
		cfg.Transport = failingTransport{t}
	}
	e, err := egress.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e, store
}

func list(t *testing.T, s *capture.Store, kind string) []capture.Item {
	t.Helper()
	p, err := s.List(context.Background(), capture.Query{Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return p.Items
}

func TestDraftEmailLandsInCaptureAndIsNeverDelivered(t *testing.T) {
	// A fake SMTP server on loopback: anything that tried to deliver would
	// connect to it. It must see no connection at all.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var conns atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			c.Close()
		}
	}()
	t.Setenv("SMTP_ADDR", ln.Addr().String())

	e, store := newEgress(t, egress.Config{})
	rec, err := e.Send(context.Background(), "draft", egress.Message{
		From: "App <app@example.test>", To: []string{"ann@example.test"}, Cc: []string{"bob@example.test"},
		Subject: "Welcome", Text: "Hello Ann", HTML: "<p>Hello Ann</p>",
		Headers: map[string]string{"X-Campaign": "spring", "X-Api-Key": "k-" + "12345"},
		Source:  "logic:welcome",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Captured || rec.ID == 0 {
		t.Fatalf("receipt = %+v", rec)
	}
	time.Sleep(50 * time.Millisecond)
	if n := conns.Load(); n != 0 {
		t.Fatalf("the fake SMTP server saw %d connections", n)
	}
	got, err := store.Get(context.Background(), rec.ID)
	if err != nil || got.Email == nil {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	m := got.Email
	if m.Subject != "Welcome" || m.Text != "Hello Ann" || m.HTML != "<p>Hello Ann</p>" || m.From != "App <app@example.test>" ||
		len(m.To) != 1 || m.Cc[0] != "bob@example.test" || got.Source != "logic:welcome" || got.Title != "Welcome" {
		t.Fatalf("captured email = %+v (%+v)", m, got)
	}
	if m.Headers["X-Campaign"][0] != "spring" || m.Headers["X-Api-Key"][0] != "[redacted]" {
		t.Fatalf("headers = %v", m.Headers)
	}
}

func TestSendValidation(t *testing.T) {
	e, store := newEgress(t, egress.Config{Limits: egress.Limits{MaxMessageBytes: 2000}})
	ok := egress.Message{From: "app@example.test", To: []string{"ann@example.test"}, Subject: "s", Text: "t"}
	cases := map[string]func(m *egress.Message){
		"no sender":         func(m *egress.Message) { m.From = "" },
		"no recipient":      func(m *egress.Message) { m.To = nil },
		"bad address":       func(m *egress.Message) { m.To = []string{"not an address"} },
		"header injection":  func(m *egress.Message) { m.Subject = "hi\r\nBcc: evil@example.test" },
		"injected header":   func(m *egress.Message) { m.Headers = map[string]string{"X-A": "b\nc"} },
		"bad header name":   func(m *egress.Message) { m.Headers = map[string]string{"X A": "b"} },
		"message too large": func(m *egress.Message) { m.Text = strings.Repeat("x", 3000) },
	}
	for name, mutate := range cases {
		m := ok
		mutate(&m)
		if _, err := e.Send(context.Background(), "draft", m); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if n := len(list(t, store, "")); n != 0 {
		t.Fatalf("rejected messages were captured: %d", n)
	}
	if _, err := e.Send(context.Background(), "draft", ok); err != nil {
		t.Fatal(err)
	}
}

func TestLongPartIsCutAndFlagged(t *testing.T) {
	e, store := newEgress(t, egress.Config{Limits: egress.Limits{MaxMessageBytes: 1 << 20, MaxRecordBody: 100}})
	rec, err := e.Send(context.Background(), "draft", egress.Message{From: "a@example.test", To: []string{"b@example.test"}, Subject: "s", Text: strings.Repeat("é", 500)})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := store.Get(context.Background(), rec.ID)
	if !got.Email.Truncated || len(got.Email.Text) > 100 || strings.ContainsRune(got.Email.Text, '�') {
		t.Fatalf("text = %d bytes, truncated=%v", len(got.Email.Text), got.Email.Truncated)
	}
}

func TestProdEgressIsRefused(t *testing.T) {
	e, store := newEgress(t, egress.Config{AllowHosts: []string{"api.example.test"}})
	if _, err := e.Send(context.Background(), "prod", egress.Message{From: "a@example.test", To: []string{"b@example.test"}, Subject: "s"}); !errors.Is(err, egress.ErrProdRefused) {
		t.Fatalf("Send in prod: %v", err)
	}
	if _, err := e.Do(context.Background(), "prod", egress.Request{Method: "GET", URL: "https://api.example.test/x"}); !errors.Is(err, egress.ErrProdRefused) {
		t.Fatalf("Do in prod: %v", err)
	}
	if _, err := e.Do(context.Background(), "qa", egress.Request{Method: "GET", URL: "https://api.example.test/x"}); err == nil {
		t.Fatal("an unknown environment must be refused")
	}
	if n := len(list(t, store, "")); n != 0 {
		t.Fatalf("refused calls were recorded: %d", n)
	}
}

func TestDraftRequestIsRecordedNotSent(t *testing.T) {
	e, store := newEgress(t, egress.Config{})
	resp, err := e.Do(context.Background(), "draft", egress.Request{
		Method: "post", URL: "https://user:" + "pw123" + "@api.example.test/v1/hooks?id=7&api_key=" + "abc123",
		Header: http.Header{"Authorization": {"Bearer " + "tok-1"}, "X-Trace": {"t1"}, "Content-Type": {"application/json"}},
		Body:   []byte(`{"name":"x","password":"` + "hunter2" + `","nested":{"client_secret":"s3"}}`),
		Source: "logic:notify",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Captured || resp.Status != http.StatusAccepted || resp.CaptureID == 0 || !strings.Contains(string(resp.Body), "captured") {
		t.Fatalf("synthetic response = %+v", resp)
	}
	items := list(t, store, capture.KindRequest)
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	got, _ := store.Get(context.Background(), items[0].ID)
	r := got.Request
	if r.Method != "POST" || r.Outcome != capture.OutcomeCaptured || got.Source != "logic:notify" {
		t.Fatalf("record = %+v", r)
	}
	if strings.Contains(r.URL, "pw123") || strings.Contains(r.URL, "user") || strings.Contains(r.URL, "abc123") || !strings.Contains(r.URL, "id=7") {
		t.Fatalf("URL = %q", r.URL)
	}
	if r.Headers["Authorization"][0] != "[redacted]" || r.Headers["X-Trace"][0] != "t1" {
		t.Fatalf("headers = %v", r.Headers)
	}
	if strings.Contains(r.Body, "hunter2") || strings.Contains(r.Body, "s3") || !strings.Contains(r.Body, `"name":"x"`) {
		t.Fatalf("body = %q", r.Body)
	}
}

func TestSecretsAreRedactedEverywhere(t *testing.T) {
	e, store := newEgress(t, egress.Config{})
	secrets := []string{"s-" + "alpha", "s-" + "beta", "s-" + "gamma", "s-" + "delta", "s-" + "eps"}
	_, err := e.Do(context.Background(), "draft", egress.Request{
		Method: "POST", URL: "https://api.example.test/?access_token=" + secrets[0] + "&q=ok",
		Header: http.Header{"Cookie": {"sid=" + secrets[1]}, "X-Auth-Token": {secrets[2]}, "Content-Type": {"application/x-www-form-urlencoded"}},
		Body:   []byte("user=ann&password=" + secrets[3] + "&token=" + secrets[4]),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := store.Get(context.Background(), list(t, store, "")[0].ID)
	dump := raw.Request.URL + raw.Request.Body
	for k, v := range raw.Request.Headers {
		dump += k + strings.Join(v, ",")
	}
	for _, s := range secrets {
		if strings.Contains(dump, s) {
			t.Fatalf("secret %q leaked into the record: %s", s, dump)
		}
	}
	if !strings.Contains(dump, "user=ann") || !strings.Contains(dump, "q=ok") {
		t.Fatalf("non-secret values were lost: %s", dump)
	}
}

func TestRequestBodyIsBounded(t *testing.T) {
	e, store := newEgress(t, egress.Config{Limits: egress.Limits{MaxRequestBytes: 1000, MaxRecordBody: 64}})
	if _, err := e.Do(context.Background(), "draft", egress.Request{Method: "POST", URL: "https://api.example.test/", Body: []byte(strings.Repeat("a", 2000))}); !errors.Is(err, egress.ErrTooLarge) {
		t.Fatalf("a body over the request cap: %v", err)
	}
	if _, err := e.Do(context.Background(), "draft", egress.Request{Method: "POST", URL: "https://api.example.test/", Header: http.Header{"Content-Type": {"application/json"}},
		Body: []byte(`{"note":"` + strings.Repeat("a", 489) + `"}`)}); err != nil {
		t.Fatal(err)
	}
	got, _ := store.Get(context.Background(), list(t, store, "")[0].ID)
	if got.Request.BodySize != 500 || len(got.Request.Body) > 64 || !got.Request.Truncated {
		t.Fatalf("record: size=%d stored=%d truncated=%v", got.Request.BodySize, len(got.Request.Body), got.Request.Truncated)
	}
}

func TestRequestValidation(t *testing.T) {
	e, _ := newEgress(t, egress.Config{})
	for name, r := range map[string]egress.Request{
		"scheme":     {Method: "GET", URL: "file:///etc/passwd"},
		"no host":    {Method: "GET", URL: "https:///x"},
		"bad method": {Method: "GE T", URL: "https://api.example.test/"},
		"bad url":    {Method: "GET", URL: "https://api.example.test/%zz"},
		"header":     {Method: "GET", URL: "https://api.example.test/", Header: http.Header{"X-A": {"b\r\nX-B: c"}}},
	} {
		if _, err := e.Do(context.Background(), "draft", r); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestAllowlistedHostPassesAndIsRecorded(t *testing.T) {
	var got struct {
		method, path, auth, body string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.method, got.path, got.auth, got.body = r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	e, store := newEgress(t, egress.Config{AllowHosts: []string{u.Host}, Transport: http.DefaultTransport})
	resp, err := e.Do(context.Background(), "draft", egress.Request{
		Method: "PUT", URL: srv.URL + "/test-mode/charge", Header: http.Header{"Authorization": {"Bearer " + "sk_test_1"}}, Body: []byte(`{"amount":5}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Captured || resp.Status != http.StatusCreated || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("response = %+v", resp)
	}
	if got.method != "PUT" || got.path != "/test-mode/charge" || got.auth != "Bearer "+"sk_test_1" || got.body != `{"amount":5}` {
		t.Fatalf("the server saw %+v", got)
	}
	items := list(t, store, capture.KindRequest)
	if len(items) != 1 {
		t.Fatalf("allowlisted requests are recorded too: %d", len(items))
	}
	rec, _ := store.Get(context.Background(), items[0].ID)
	if rec.Request.Outcome != capture.OutcomePassed || rec.Request.Status != 201 || rec.Request.Headers["Authorization"][0] != "[redacted]" {
		t.Fatalf("record = %+v", rec.Request)
	}
}

func TestOtherHostsStayCapturedWhenAnotherIsAllowlisted(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	e, store := newEgress(t, egress.Config{AllowHosts: []string{"api.example.test"}, Transport: http.DefaultTransport})
	resp, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: "http://" + u.Host + "/"})
	if err != nil || !resp.Captured || hits.Load() != 0 {
		t.Fatalf("resp=%+v err=%v hits=%d", resp, err, hits.Load())
	}
	if n := len(list(t, store, capture.KindRequest)); n != 1 {
		t.Fatalf("items = %d", n)
	}
}

func TestAllowlistedNameMayNotReachPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	// "localhost" is a name that resolves to loopback: an allowlist entry for a
	// name must not open the machine's own network.
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	e, err := egress.New(egress.Config{Store: store, AllowHosts: []string{"localhost"}}) // default transport
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: "http://localhost:" + u.Port() + "/"})
	if err == nil {
		t.Fatalf("a private address behind an allowlisted name was reached: %+v", resp)
	}
	items := list(t, store, capture.KindRequest)
	if len(items) != 1 {
		t.Fatalf("the failed attempt must be recorded: %d", len(items))
	}
	rec, _ := store.Get(context.Background(), items[0].ID)
	if rec.Request.Outcome != capture.OutcomeFailed || rec.Request.Error == "" {
		t.Fatalf("record = %+v", rec.Request)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var other atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	defer target.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer src.Close()
	u, _ := url.Parse(src.URL)
	e, _ := newEgress(t, egress.Config{AllowHosts: []string{u.Host}, Transport: http.DefaultTransport})
	resp, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: src.URL})
	if err != nil || resp.Status != http.StatusFound || other.Load() != 0 {
		t.Fatalf("resp=%+v err=%v followed=%d", resp, err, other.Load())
	}
}

func TestResponseBodyIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("z", 5000))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	e, _ := newEgress(t, egress.Config{AllowHosts: []string{u.Host}, Transport: http.DefaultTransport, Limits: egress.Limits{MaxResponseBytes: 1000}})
	resp, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: srv.URL})
	if err != nil || len(resp.Body) != 1000 || !resp.Truncated {
		t.Fatalf("len=%d truncated=%v err=%v", len(resp.Body), resp.Truncated, err)
	}
}

func TestTransportAdapter(t *testing.T) {
	e, store := newEgress(t, egress.Config{})
	client := &http.Client{Transport: e.Transport("draft", "app:frontend")}
	resp, err := client.Post("https://api.example.test/hook", "text/plain", strings.NewReader("ping"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusAccepted || resp.Header.Get("X-Schematic-Captured") != "true" || !strings.Contains(string(body), "captured") {
		t.Fatalf("status=%d header=%v body=%s", resp.StatusCode, resp.Header, body)
	}
	items := list(t, store, capture.KindRequest)
	if len(items) != 1 || items[0].Source != "app:frontend" {
		t.Fatalf("items = %+v", items)
	}
	prod := &http.Client{Transport: e.Transport("prod", "")}
	if _, err := prod.Get("https://api.example.test/"); !errors.Is(err, egress.ErrProdRefused) {
		t.Fatalf("prod transport: %v", err)
	}
}
