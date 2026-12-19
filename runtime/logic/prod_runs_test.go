package logic_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/logic"
)

// Fake prod secrets, built from pieces so no scanner mistakes them for keys.
var (
	prodMailKey  = "mk_pr" + "od_0123456789abcdef"
	prodAPIToken = "tok_pr" + "od_fedcba9876543210"
)

// echoMail is a mail server that refuses the login and quotes the password in
// its answer, as a careless server may.
type echoMail struct{}

func (echoMail) Host() string { return "smtp.example.test" }
func (echoMail) Deliver(_ context.Context, m egress.Message) error {
	return fmt.Errorf("535 5.7.8 authentication failed for password %q", m.Credential)
}

// echoTransport fails every request and quotes the Authorization header.
type echoTransport struct{}

func (echoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("malformed HTTP response %q", r.Header.Get("Authorization"))
}

// prodRig builds a prod executor over a prod egress with the transports given
// and records what OnRun hears.
func prodRig(t *testing.T, callCfg, integCfg string, prod *egress.ProdConfig) (*rig, func() []logic.Run) {
	t.Helper()
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	eg, err := egress.New(egress.Config{Store: store, Prod: prod})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var heard []logic.Run
	nodes, edges := outboundGraphWith(callCfg, integCfg, true)
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) {
		c.Env, c.Egress = "prod", eg
		c.Credentials = fakeCreds{"prod/MAIL_KEY": prodMailKey, "prod/API_TOKEN": prodAPIToken}
		c.OnRun = func(r logic.Run) { mu.Lock(); heard = append(heard, r); mu.Unlock() }
	}})
	return r, func() []logic.Run { mu.Lock(); defer mu.Unlock(); return append([]logic.Run(nil), heard...) }
}

func doProd(r *rig) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/prod/api/go", strings.NewReader(`{}`))
	req.Header.Set(logic.HeaderEnvironment, "prod")
	req.Header.Set(logic.HeaderRoute, "api/http.hook")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.exec.ServeHTTP(w, req)
	return w
}

// M12 for prod runs: prod sends with real credentials, and a prod run that
// fails while a secret is in play keeps a record, heard by OnRun and listed
// by Runs and Latest, that names the failure and never the secret: not when
// the mail server quotes the password, not when the transport quotes the
// Authorization header.
func TestM12ProdRunRecordsHoldNoSecret(t *testing.T) {
	ledger := egress.NewLedger(0)
	cases := []struct {
		name, call, integ, want string
		prod                    *egress.ProdConfig
	}{
		{"mail", `{"target":"mail","action":"send","input":{"to":["ann@example.test"],"subject":"s","text":"t"}}`,
			`{"preset":"email","from":"App <app@example.test>","credentials":{"apiKey":"MAIL_KEY"}}`,
			"delivering the email to smtp.example.test failed", &egress.ProdConfig{Meta: ledger, Mail: echoMail{}}},
		{"request", `{"target":"mail","action":"request","input":{"method":"POST","path":"/orders"}}`,
			`{"preset":"http-api","baseURL":"https://api.example.test","auth":"bearer","credentials":{"token":"API_TOKEN"}}`,
			"the request to api.example.test failed", &egress.ProdConfig{Meta: ledger, Transport: echoTransport{}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, heard := prodRig(t, c.call, c.integ, c.prod)
			w := doProd(r)
			if w.Code != 500 || !strings.Contains(w.Body.String(), c.want) {
				t.Fatalf("response = %d %s", w.Code, w.Body)
			}
			runs, latest := r.exec.Runs("api"), r.exec.Latest()
			if len(runs) != 1 || runs[0].Status != logic.StatusError || !strings.Contains(runs[0].Error, c.want) ||
				len(latest) != 1 || latest[0].ID != runs[0].ID || len(heard()) != 1 {
				t.Fatalf("runs = %+v, latest = %+v, heard = %+v", runs, latest, heard())
			}
			raw, _ := json.Marshal(map[string]any{"runs": runs, "latest": latest, "heard": heard(), "body": w.Body.String()})
			for _, s := range []string{prodMailKey, prodAPIToken} {
				if strings.Contains(string(raw), s) {
					t.Fatalf("a prod secret is in the run records: %s", raw)
				}
			}
		})
	}
}
