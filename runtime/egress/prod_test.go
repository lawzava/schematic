package egress_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
)

// recorder keeps the metadata records of prod.
type recorder struct {
	mu   sync.Mutex
	list []egress.Meta
}

func (r *recorder) Record(_ context.Context, m egress.Meta) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, m)
}

func (r *recorder) all() []egress.Meta {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]egress.Meta(nil), r.list...)
}

type fakeMail struct {
	got  []egress.Message
	fail error
}

func (f *fakeMail) Host() string { return "smtp.example.test" }
func (f *fakeMail) Deliver(_ context.Context, m egress.Message) error {
	if f.fail != nil {
		return f.fail
	}
	f.got = append(f.got, m)
	return nil
}

type fakeNet struct {
	seen []*http.Request
}

func (f *fakeNet) RoundTrip(r *http.Request) (*http.Response, error) {
	f.seen = append(f.seen, r)
	return &http.Response{
		StatusCode: 201, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(`{"ok":true}`)), Request: r,
	}, nil
}

func newStoreFor(t *testing.T) *capture.Store {
	t.Helper()
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// M5.1: prod egress sends for real over the same single path, records metadata
// only, and never writes the capture inbox.
func TestProdRequestIsSentAndOnlyMetadataIsRecorded(t *testing.T) {
	fn := &fakeNet{}
	store := newStoreFor(t)
	meta := &recorder{}
	e, err := egress.New(egress.Config{Store: store, Transport: failingTransport{t}, Prod: &egress.ProdConfig{Meta: meta, Transport: fn}})
	if err != nil {
		t.Fatal(err)
	}
	if !e.Serves("prod") || !e.Serves("draft") || e.Serves("qa") {
		t.Fatal("Serves: prod and draft only")
	}
	res, err := e.Do(context.Background(), "prod", egress.Request{
		Method: "POST", URL: "https://api.example.test/v1/charge?token=" + "tok-" + "12345", Body: []byte(`{"amount":5}`),
		Header: http.Header{"Authorization": {"Bearer " + "sk-" + "live-1"}}, Source: "logic:pay/api",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 201 || res.Captured || res.CaptureID != 0 || !strings.Contains(string(res.Body), "ok") {
		t.Fatalf("response = %+v", res)
	}
	if len(fn.seen) != 1 || fn.seen[0].Header.Get("Authorization") == "" {
		t.Fatalf("the request was not sent with its credential: %v", fn.seen)
	}
	got := meta.all()
	if len(got) != 1 {
		t.Fatalf("meta = %+v", got)
	}
	m := got[0]
	if m.Host != "api.example.test" || m.Status != 201 || m.Source != "logic:pay/api" || m.Kind != "request" || m.At.IsZero() {
		t.Fatalf("meta = %+v", m)
	}
	if strings.Contains(m.Host+m.Source+m.Outcome+m.Error, "tok-") {
		t.Fatalf("meta leaks the query: %+v", m)
	}
	if n := len(list(t, store, "")); n != 0 {
		t.Fatalf("prod wrote %d items to the capture inbox", n)
	}
}

func TestProdIgnoresTheDraftAllowlistAndRefusesPrivateAddresses(t *testing.T) {
	hit := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit <- struct{}{}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	store := newStoreFor(t)
	meta := &recorder{}
	// The draft allowlist names this loopback server; prod must not honor it.
	e, err := egress.New(egress.Config{Store: store, AllowHosts: []string{host}, Prod: &egress.ProdConfig{Meta: meta}})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{srv.URL + "/x", "http://10.0.0.5/x", "http://192.168.1.9:8080/x", "http://[::1]:9/x", "http://100.64.1.1/x", "http://169.254.169.254/x"} {
		_, err := e.Do(context.Background(), "prod", egress.Request{Method: "GET", URL: target, Source: "logic:a/b"})
		if err == nil || !strings.Contains(err.Error(), "not public") {
			t.Errorf("%s: err = %v, want a refusal for a non-public address", target, err)
		}
	}
	select {
	case <-hit:
		t.Fatal("prod reached a loopback server")
	default:
	}
	if n := len(list(t, store, "")); n != 0 {
		t.Fatalf("prod wrote %d items to the capture inbox", n)
	}
	for _, m := range meta.all() {
		if m.Outcome != "failed" || m.Status != 0 {
			t.Errorf("failed call recorded as %+v", m)
		}
	}
}

func TestProdEmailIsDeliveredAndNeverCaptured(t *testing.T) {
	store := newStoreFor(t)
	meta := &recorder{}
	mail := &fakeMail{}
	e, err := egress.New(egress.Config{Store: store, Prod: &egress.ProdConfig{Meta: meta, Mail: mail}})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := e.Send(context.Background(), "prod", egress.Message{
		From: "App <app@example.test>", To: []string{"ann@example.test"}, Subject: "Hello", Text: "hi", Source: "logic:welcome/mail", Credential: "mk-" + "123",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Captured || rec.ID != 0 {
		t.Fatalf("receipt = %+v", rec)
	}
	if len(mail.got) != 1 || mail.got[0].Subject != "Hello" || mail.got[0].Credential != "mk-123" {
		t.Fatalf("delivered = %+v", mail.got)
	}
	if got := meta.all(); len(got) != 1 || got[0].Kind != "email" || got[0].Host != "smtp.example.test" || got[0].Outcome != "sent" {
		t.Fatalf("meta = %+v", got)
	}
	if n := len(list(t, store, "")); n != 0 {
		t.Fatalf("prod wrote %d items to the capture inbox", n)
	}
	// Validation is the draft's: a bad address never reaches the transport.
	if _, err := e.Send(context.Background(), "prod", egress.Message{From: "app@example.test", To: []string{"nope"}, Subject: "s"}); err == nil {
		t.Fatal("a bad address was accepted")
	}
	if len(mail.got) != 1 {
		t.Fatal("an invalid message was delivered")
	}
}

func TestProdEmailWithoutTransportFailsAndDeliveryFailureIsRecorded(t *testing.T) {
	store := newStoreFor(t)
	meta := &recorder{}
	e, err := egress.New(egress.Config{Store: store, Prod: &egress.ProdConfig{Meta: meta}})
	if err != nil {
		t.Fatal(err)
	}
	msg := egress.Message{From: "app@example.test", To: []string{"ann@example.test"}, Subject: "s", Text: "t"}
	if _, err := e.Send(context.Background(), "prod", msg); !errors.Is(err, egress.ErrNoMailTransport) {
		t.Fatalf("no transport: %v", err)
	}
	mail := &fakeMail{fail: errors.New("535 bad credentials for " + "mk-" + "123")}
	e, err = egress.New(egress.Config{Store: store, Prod: &egress.ProdConfig{Meta: meta, Mail: mail}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Send(context.Background(), "prod", msg)
	if err == nil {
		t.Fatal("a failed delivery reported success")
	}
	got := meta.all()
	if len(got) == 0 || got[len(got)-1].Outcome != "failed" {
		t.Fatalf("meta = %+v", got)
	}
	for _, m := range got {
		if strings.Contains(m.Error, "mk-123") {
			t.Fatalf("the credential leaked into the record: %+v", m)
		}
	}
}

func TestDraftIsUnchangedByAProdConfig(t *testing.T) {
	store := newStoreFor(t)
	e, err := egress.New(egress.Config{Store: store, Transport: failingTransport{t}, Prod: &egress.ProdConfig{Meta: &recorder{}}})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := e.Send(context.Background(), "draft", egress.Message{From: "a@example.test", To: []string{"b@example.test"}, Subject: "s"})
	if err != nil || !rec.Captured {
		t.Fatalf("draft send = %+v, %v", rec, err)
	}
	res, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: "https://api.example.test/x"})
	if err != nil || !res.Captured {
		t.Fatalf("draft request = %+v, %v", res, err)
	}
}
