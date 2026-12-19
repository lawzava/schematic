package integration_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/integration"
)

type metaLog struct {
	mu   sync.Mutex
	list []egress.Meta
}

func (m *metaLog) Record(_ context.Context, x egress.Meta) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.list = append(m.list, x)
}

type mailLog struct{ got []egress.Message }

func (m *mailLog) Host() string { return "smtp.example.test" }
func (m *mailLog) Deliver(_ context.Context, x egress.Message) error {
	m.got = append(m.got, x)
	return nil
}

type netLog struct{ seen []*http.Request }

func (n *netLog) RoundTrip(r *http.Request) (*http.Response, error) {
	n.seen = append(n.seen, r)
	return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"ok":true}`)), Request: r}, nil
}

// prodRig is a Runner in prod over an egress with prod enabled. The draft
// credential is set under the same name: prod must never see it.
func prodRig(t *testing.T, draft, prod map[string]string) (*integration.Runner, *envCreds, *mailLog, *netLog, *capture.Store, *metaLog) {
	t.Helper()
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	mail, nl, meta := &mailLog{}, &netLog{}, &metaLog{}
	eg, err := egress.New(egress.Config{Store: store, Prod: &egress.ProdConfig{Meta: meta, Mail: mail, Transport: nl}})
	if err != nil {
		t.Fatal(err)
	}
	c := &envCreds{byEnv: map[string]map[string]string{"draft": draft, "prod": prod}}
	return &integration.Runner{Out: eg, Creds: c, Env: "prod"}, c, mail, nl, store, meta
}

// M5.1: a prod integration with a missing prod credential is an error, never a
// stub, and it never reads the draft credential of the same name.
func TestProdMissingCredentialIsAnErrorNotAStub(t *testing.T) {
	run, c, mail, nl, store, _ := prodRig(t, map[string]string{"API_TOKEN": "draft-" + "token", "MAIL_KEY": "draft-" + "key"}, nil)

	_, err := run.Do(context.Background(), apiPreset("bearer", map[string]string{"token": "API_TOKEN"}), "request", []byte(`{"path":"/x"}`), "logic:a/b")
	if err == nil || !strings.Contains(err.Error(), "API_TOKEN") || !strings.Contains(err.Error(), "prod") {
		t.Fatalf("prod request without its credential: %v", err)
	}
	_, err = run.Do(context.Background(), emailPreset(), "send", []byte(`{"to":"a@example.test","subject":"s","text":"t"}`), "logic:a/b")
	if err == nil || !strings.Contains(err.Error(), "MAIL_KEY") {
		t.Fatalf("prod send without its credential: %v", err)
	}
	// An email preset that names no credential is not a stub either.
	p := emailPreset()
	p.Credentials = nil
	if _, err = run.Do(context.Background(), p, "send", []byte(`{"to":"a@example.test","subject":"s","text":"t"}`), "x"); err == nil {
		t.Fatal("prod send with no credential configured succeeded")
	}
	if len(nl.seen) != 0 || len(mail.got) != 0 {
		t.Fatalf("something was sent: %d requests, %d mails", len(nl.seen), len(mail.got))
	}
	for _, asked := range c.asked {
		if !strings.HasPrefix(asked, "prod/") {
			t.Fatalf("a credential was read outside prod: %s", asked)
		}
	}
	if p, _ := store.List(context.Background(), capture.Query{}); len(p.Items) != 0 {
		t.Fatalf("prod wrote %d capture items", len(p.Items))
	}
}

func TestProdUsesTheProdCredentialAndSendsForReal(t *testing.T) {
	run, _, mail, nl, store, meta := prodRig(t, map[string]string{"API_TOKEN": "draft-" + "token"}, map[string]string{"API_TOKEN": "prod-" + "token", "MAIL_KEY": "prod-" + "key"})

	out, err := run.Do(context.Background(), apiPreset("bearer", map[string]string{"token": "API_TOKEN"}), "request", []byte(`{"path":"/x"}`), "logic:a/b")
	if err != nil {
		t.Fatal(err)
	}
	res := out.(map[string]any)
	if res["status"] != 200 || res["captured"] != false || res["stubbed"] != false {
		t.Fatalf("result = %v", res)
	}
	if len(nl.seen) != 1 || nl.seen[0].Header.Get("Authorization") != "Bearer prod-token" {
		t.Fatalf("request = %+v", nl.seen)
	}
	out, err = run.Do(context.Background(), emailPreset(), "send", []byte(`{"to":"a@example.test","subject":"s","text":"t"}`), "logic:a/mail")
	if err != nil {
		t.Fatal(err)
	}
	if r := out.(map[string]any); r["captured"] != false || r["stubbed"] != false {
		t.Fatalf("send result = %v", r)
	}
	if len(mail.got) != 1 || mail.got[0].Credential != "prod-key" {
		t.Fatalf("mail = %+v", mail.got)
	}
	if len(meta.list) != 2 {
		t.Fatalf("meta = %+v", meta.list)
	}
	if p, _ := store.List(context.Background(), capture.Query{}); len(p.Items) != 0 {
		t.Fatalf("prod wrote %d capture items", len(p.Items))
	}
}

func TestProdIsRefusedWhenEgressHasNoProdAndNoCredentialIsRead(t *testing.T) {
	r := newRig(t, "prod", map[string]string{"API_TOKEN": fakeToken})
	_, err := do(t, r, apiPreset("bearer", map[string]string{"token": "API_TOKEN"}), "request", `{"path":"/x"}`)
	if !errors.Is(err, egress.ErrProdRefused) || len(r.creds.asked) != 0 {
		t.Fatalf("err = %v, asked = %v", err, r.creds.asked)
	}
}
