package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/integration"
)

// fakeOut is an egress.Outbound that answers with what the test sets.
type fakeOut struct {
	res *egress.Response
	err error
	got egress.Request
}

func (f *fakeOut) Send(context.Context, string, egress.Message) (egress.Receipt, error) {
	return egress.Receipt{}, errors.New("unused")
}

func (f *fakeOut) Do(_ context.Context, _ string, r egress.Request) (*egress.Response, error) {
	f.got = r
	return f.res, f.err
}

func fakeRunner(out *fakeOut, token string) (*integration.Runner, integration.Preset) {
	c := &creds{values: map[string]string{"API_TOKEN": token}}
	return &integration.Runner{Out: out, Creds: c, Env: "draft"}, apiPreset("bearer", map[string]string{"token": "API_TOKEN"})
}

func runRequest(t *testing.T, r *integration.Runner, p integration.Preset) (map[string]any, error) {
	t.Helper()
	out, err := r.Do(context.Background(), p, "request", []byte(`{"path":"/x"}`), "test")
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

// Codex P1 3: scrubbing happens after JSON decoding. A body that spells the
// credential with JSON escapes does not carry it past the runner, in a string,
// a key, a nested value, a number or a JSON string that holds JSON.
func TestScrubFollowsJSONDecoding(t *testing.T) {
	token := "abcdef" + "123456"
	body := `{"echo":"abcdef\u0031\u0032\u0033\u0034\u0035\u0036","k\u0065y":{"abcdef\u0031\u0032\u0033\u0034\u0035\u0036":1},"n":["x abcdef123456 y"],"nested":"{\"v\":\"abcdef\\u0031\\u0032\\u0033\\u0034\\u0035\\u0036\"}","keep":"ok"}`
	out := &fakeOut{res: &egress.Response{Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body)}}
	r, p := fakeRunner(out, token)
	res, err := runRequest(t, r, p)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(res)
	if strings.Contains(string(encoded), token) {
		t.Fatalf("the credential is in the result: %s", encoded)
	}
	echo := res["body"].(map[string]any)["echo"]
	if echo != "[redacted]" {
		t.Fatalf("echo = %v", echo)
	}
	// What is not the credential survives.
	if res["body"].(map[string]any)["keep"] != "ok" {
		t.Fatalf("body = %v", res["body"])
	}
}

// Codex P1 4: every credential is scrubbed, whatever its length.
func TestShortCredentialsAreScrubbedInBodyHeaderAndError(t *testing.T) {
	token := "ab1c2"
	out := &fakeOut{res: &egress.Response{Status: 200,
		Header: http.Header{"Content-Type": {"text/plain"}, "X-Echo": {"got " + token}},
		Body:   []byte("you sent " + token)}}
	r, p := fakeRunner(out, token)
	res, err := runRequest(t, r, p)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(mustJSON(res)); strings.Contains(s, token) {
		t.Fatalf("a short credential is in the result: %s", s)
	}
	out = &fakeOut{err: errors.New("egress: upstream said " + token)}
	r, p = fakeRunner(out, token)
	if _, err := runRequest(t, r, p); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("error = %v", err)
	}
	// A non-JSON body that hides the credential behind escapes is withheld.
	out = &fakeOut{res: &egress.Response{Status: 200, Header: http.Header{"Content-Type": {"text/plain"}}, Body: []byte(`{"v":"ab\u0031c2"}`)}}
	r, p = fakeRunner(out, token)
	res, err = runRequest(t, r, p)
	if err != nil || res["body"] != "[redacted]" {
		t.Fatalf("escaped echo = %v, %v", res, err)
	}
}

// Round 3, 1: a number that spells the credential in another notation is
// checked before any conversion, and numbers stay as the server wrote them.
func TestScrubCatchesNumbersInAnotherNotation(t *testing.T) {
	token := "123456" + "789"
	body := `{"echo":1.23456789e8,"exp":123456789E0,"frac":123456789.0,"int":123456789,"ok":5,"small":1.5}`
	out := &fakeOut{res: &egress.Response{Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body)}}
	r, p := fakeRunner(out, token)
	res, err := runRequest(t, r, p)
	if err != nil {
		t.Fatal(err)
	}
	m := res["body"].(map[string]any)
	for _, k := range []string{"echo", "exp", "frac", "int"} {
		if m[k] != "[redacted]" {
			t.Errorf("%s = %v", k, m[k])
		}
	}
	if m["ok"] != float64(5) || m["small"] != float64(1.5) {
		t.Errorf("other numbers changed: ok=%v small=%v", m["ok"], m["small"])
	}
	if s := string(mustJSON(res)); strings.Contains(s, token) {
		t.Fatalf("the credential is in the result: %s", s)
	}
}

// Round 3, 2: escapes that outlast the decoding limit are withheld, not
// passed on.
func TestScrubWithholdsDeeplyEscapedText(t *testing.T) {
	token := "abcdef" + "123456"
	// The first character, escaped six levels deep: each pass of decoding
	// removes one level, so the text outlasts the decoding limit.
	first := "\\u0061"
	for i := 0; i < 6; i++ {
		first = strings.ReplaceAll(first, "\\", "\\u005c")
	}
	deep := first + token[1:]
	out := &fakeOut{res: &egress.Response{Status: 200,
		Header: http.Header{"Content-Type": {"application/json"}, "X-Echo": {deep}},
		Body:   mustJSON(map[string]any{"v": deep, "keep": "ok"})}}
	r, p := fakeRunner(out, token)
	res, err := runRequest(t, r, p)
	if err != nil {
		t.Fatal(err)
	}
	m := res["body"].(map[string]any)
	if m["v"] != "[withheld]" || m["keep"] != "ok" {
		t.Fatalf("body = %v", m)
	}
	if res["headers"].(map[string]any)["x-echo"] != "[withheld]" {
		t.Fatalf("headers = %v", res["headers"])
	}
	out = &fakeOut{err: errors.New("upstream said " + deep)}
	r, p = fakeRunner(out, token)
	if _, err := runRequest(t, r, p); err == nil || err.Error() != "[withheld]" {
		t.Fatalf("error = %v", err)
	}
}

// Round 3, 3: a response header whose name holds a credential is dropped.
func TestScrubDropsHeaderNamesThatHoldACredential(t *testing.T) {
	token := "abc" + "123"
	out := &fakeOut{res: &egress.Response{Status: 200, Header: http.Header{
		"Content-Type": {"text/plain"}, "X-Abc123": {"1"}, "X-ABC123-Id": {"2"}, "X-Fine": {"3"}}, Body: []byte("ok")}}
	r, p := fakeRunner(out, token)
	res, err := runRequest(t, r, p)
	if err != nil {
		t.Fatal(err)
	}
	h := res["headers"].(map[string]any)
	if len(h) != 2 || h["x-fine"] != "3" || h["content-type"] != "text/plain" {
		t.Fatalf("headers = %v", h)
	}
	if s := strings.ToLower(string(mustJSON(res))); strings.Contains(s, token) {
		t.Fatalf("the credential is in the result: %s", s)
	}
}

// Codex P1 5: the path is decoded fully before it is judged.
func TestPathDecodingCannotHideATraversal(t *testing.T) {
	r := newRig(t, "draft", nil)
	p := apiPreset("none", nil)
	for _, path := range []string{
		"/%2e%2e%5cadmin", "/a%5cb", "/a%5Cb", "/a%2fb", "/a%2Fb", "/%252e%252e/x", "/%252f", "/%255c", "/%255C",
		"/%2E%2e/x", "/%2e%2E/x", "/%00", "/a%2500b", "/%252e%252E/x", "/%25252e%25252e/x", "/a/%2e/b",
	} {
		raw, _ := json.Marshal(map[string]any{"path": path})
		if _, err := do(t, r, p, "request", string(raw)); err == nil {
			t.Errorf("path %q was accepted", path)
		}
	}
	if n := len(r.items(t, "")); n != 0 {
		t.Fatalf("a refused path was recorded %d times", n)
	}
	// Ordinary encoded text still passes.
	raw, _ := json.Marshal(map[string]any{"path": "/a%20b/c%3Fd"})
	if _, err := do(t, r, p, "request", string(raw)); err != nil {
		t.Fatalf("an ordinary encoded path: %v", err)
	}
}

// Codex P1 2, runner side: a failed allowlisted request through the real
// egress leaves no credential in the record or the returned error.
func TestAllowlistedFailureNeverHoldsTheCredential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hj, _ := w.(http.Hijacker)
		c, buf, _ := hj.Hijack()
		_, _ = buf.WriteString("HTTP/1.1 " + req.Header.Get("Authorization")[7:] + " broken\r\n\r\n")
		_ = buf.Flush()
		c.Close()
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	r := newRig(t, "draft", map[string]string{"API_TOKEN": fakeToken}, u.Host)
	p := apiPreset("bearer", map[string]string{"token": "API_TOKEN"})
	p.BaseURL = srv.URL
	_, err := do(t, r, p, "request", `{"path":"/x"}`)
	if err == nil || strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("err = %v", err)
	}
	for _, it := range r.items(t, capture.KindRequest) {
		if strings.Contains(string(mustJSON(it)), fakeToken) {
			t.Fatalf("the record holds the credential: %s", mustJSON(it))
		}
	}
}
