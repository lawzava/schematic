package api

import (
	"context"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
)

// M4.5: the API lists and reads the capture inbox of an environment for the
// user, and what it returns holds no secret.
func TestM45CapturesAreListedAndRead(t *testing.T) {
	e := newEnv(t)
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	eg, err := egress.New(egress.Config{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	secret := "sk-" + "live-9f8e7d"
	rec, err := eg.Send(ctx, "draft", egress.Message{From: "app@example.test", To: []string{"ann@example.test"}, Subject: "Welcome", Text: "Hi Ann", HTML: "<b>Hi</b>", Source: "logic:welcome"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eg.Do(ctx, "draft", egress.Request{Method: "POST", URL: "https://api.example.test/v1?api_key=" + secret,
		Header: map[string][]string{"Authorization": {"Bearer " + secret}, "Content-Type": {"application/json"}}, Body: []byte(`{"token":"` + secret + `","ok":1}`)}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project,
		Captures: map[string]CaptureSource{"draft": store}}))
	t.Cleanup(srv.Close)
	base := srv.URL + "/api/projects/" + e.project + "/environments/draft/captures"

	code, body := doJSON(t, "GET", base, "")
	items, _ := body["items"].([]any)
	if code != 200 || len(items) != 2 {
		t.Fatalf("GET captures = %d %v", code, body)
	}
	newest := items[0].(map[string]any)
	if newest["kind"] != "request" || newest["email"] != nil || newest["request"] != nil {
		t.Fatalf("a list holds summaries only: %v", newest)
	}
	code, body = doJSON(t, "GET", base+"?kind=email", "")
	if items, _ = body["items"].([]any); code != 200 || len(items) != 1 || items[0].(map[string]any)["title"] != "Welcome" {
		t.Fatalf("kind filter = %d %v", code, body)
	}
	code, body = doJSON(t, "GET", base+"?limit=1", "")
	if items, _ = body["items"].([]any); code != 200 || len(items) != 1 || body["next"] == nil {
		t.Fatalf("limit = %d %v", code, body)
	}

	code, body = doJSON(t, "GET", base+"/"+capID(rec.ID), "")
	mail, _ := body["email"].(map[string]any)
	if code != 200 || mail["subject"] != "Welcome" || mail["text"] != "Hi Ann" || mail["html"] != "<b>Hi</b>" || body["source"] != "logic:welcome" {
		t.Fatalf("GET email = %d %v", code, body)
	}
	code, body = doJSON(t, "GET", base+"/"+capID(rec.ID+1), "")
	req, _ := body["request"].(map[string]any)
	if code != 200 || req["method"] != "POST" || req["outcome"] != "captured" {
		t.Fatalf("GET request = %d %v", code, body)
	}
	// Nothing the API returns carries the secret.
	for _, u := range []string{base, base + "/" + capID(rec.ID+1)} {
		resp, err := srv.Client().Get(u)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(raw), secret) {
			t.Fatalf("%s leaks the secret: %s", u, raw)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
		}
	}

	if code, _ = doJSON(t, "GET", base+"/9999", ""); code != 404 {
		t.Fatalf("missing item = %d", code)
	}
	if code, _ = doJSON(t, "GET", base+"/abc", ""); code != 400 {
		t.Fatalf("bad id = %d", code)
	}
	if code, _ = doJSON(t, "GET", base+"?kind=sms", ""); code != 400 {
		t.Fatalf("bad kind = %d", code)
	}
	if code, _ = doJSON(t, "GET", base+"?limit=0", ""); code != 400 {
		t.Fatalf("bad limit = %d", code)
	}
	if code, _ = doJSON(t, "GET", base+"?before=x", ""); code != 400 {
		t.Fatalf("bad before = %d", code)
	}
	if code, _ = doJSON(t, "GET", srv.URL+"/api/projects/"+e.project+"/environments/prod/captures", ""); code != 404 {
		t.Fatalf("an environment without an inbox = %d", code)
	}
	if code, _ = doJSON(t, "GET", srv.URL+"/api/projects/other/environments/draft/captures", ""); code != 404 {
		t.Fatalf("other project = %d", code)
	}
	if code, _ = doJSON(t, "DELETE", base+"/"+capID(rec.ID), ""); code == 200 || code == 204 {
		t.Fatalf("captures are read-only, DELETE = %d", code)
	}
}

func capID(n int64) string { return strconv.FormatInt(n, 10) }
