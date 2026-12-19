package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lawzava/schematic/feedback"
)

var tinyPNG = []byte{
	0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
	0, 0, 0, 0x0d, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89,
	0, 0, 0, 0x0d, 'I', 'D', 'A', 'T', 0x78, 0x9c, 0x63, 0xf8, 0xcf, 0xc0, 0xf0, 0x1f, 0, 0x05, 0, 0x01, 0xff, 0x89, 0x99, 0x3d, 0x1d,
	0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
}

func newServer(t *testing.T, ui fstest.MapFS) http.Handler {
	t.Helper()
	store, err := feedback.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{Version: "test-1", Feedback: store, UI: ui})
}

func do(h http.Handler, method, target string, body io.Reader, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHealth(t *testing.T) {
	rec := do(newServer(t, nil), "GET", "/api/health", nil)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["status"] != "ok" || got["version"] != "test-1" {
		t.Fatalf("body = %v", got)
	}
}

const validBody = `{"note":"arrow is too wobbly","device":{"userAgent":"ua","viewport":{"w":390,"h":844},"dpr":3,"maxTouchPoints":5,"pointerTypes":["touch"]}}`

func postFeedback(h http.Handler, body string) *httptest.ResponseRecorder {
	return do(h, "POST", "/api/feedback", strings.NewReader(body), "Content-Type", "application/json")
}

func TestFeedbackRoundTrip(t *testing.T) {
	h := newServer(t, nil)
	shot := "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG)
	body, _ := json.Marshal(map[string]any{
		"note":       "with picture",
		"screenshot": shot,
		"state":      map[string]any{"camera": map[string]any{"zoom": 2}},
		"device":     map[string]any{"userAgent": "ua", "viewport": map[string]int{"w": 1, "h": 2}, "dpr": 2, "maxTouchPoints": 0, "pointerTypes": []string{"mouse"}},
	})
	rec := postFeedback(h, string(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST status = %d body=%s", rec.Code, rec.Body)
	}
	var created struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("POST body = %s (%v)", rec.Body, err)
	}

	// A second, later bundle so the list order is visible.
	rec2 := postFeedback(h, validBody)
	var second struct{ ID string }
	_ = json.Unmarshal(rec2.Body.Bytes(), &second)

	rec = do(h, "GET", "/api/feedback", nil)
	var list []struct{ ID, Note, CreatedAt string }
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != second.ID || list[1].ID != created.ID || list[1].Note != "with picture" || list[0].CreatedAt == "" {
		t.Fatalf("list = %+v", list)
	}

	rec = do(h, "GET", "/api/feedback/"+created.ID, nil)
	if rec.Code != 200 {
		t.Fatalf("GET bundle status = %d", rec.Code)
	}
	var bundle feedback.Bundle
	if err := json.Unmarshal(rec.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	if bundle.Note != "with picture" || !bundle.HasScreenshot || bundle.Device.Viewport.H != 2 {
		t.Fatalf("bundle = %+v", bundle)
	}
	if strings.Contains(rec.Body.String(), "base64") {
		t.Fatal("bundle response embeds the screenshot; it should link to screenshot.png")
	}

	rec = do(h, "GET", "/api/feedback/"+created.ID+"/screenshot.png", nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(rec.Body.Bytes(), tinyPNG) {
		t.Fatalf("screenshot: status=%d type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestFeedbackRejects(t *testing.T) {
	h := newServer(t, nil)
	cases := []struct {
		name string
		body string
		want int
	}{
		{"invalid json", `{"note":`, http.StatusBadRequest},
		{"not an object", `[1,2]`, http.StatusBadRequest},
		{"empty note", `{"note":"","device":{}}`, http.StatusBadRequest},
		{"bad screenshot", `{"note":"x","screenshot":"data:image/png;base64,AAAA","device":{}}`, http.StatusBadRequest},
		{"trailing garbage", validBody + `{}`, http.StatusBadRequest},
		{"state nested too deep", `{"note":"x","state":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `,"device":{}}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := postFeedback(h, c.body)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, c.want, rec.Body)
			}
			var e struct{ Error string }
			if json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Error == "" {
				t.Fatalf("error body is not {error}: %s", rec.Body)
			}
		})
	}
}

func TestFeedbackBodyLimit(t *testing.T) {
	h := newServer(t, nil)
	// A syntactically fine body that is one byte over the limit.
	prefix := `{"note":"`
	pad := strings.Repeat("a", MaxBodyBytes-len(prefix)-len(`"}`)+1)
	rec := postFeedback(h, prefix+pad+`"}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	// Exactly at the limit is not a 413 (it fails validation instead).
	pad = strings.Repeat("a", MaxBodyBytes-len(prefix)-len(`"}`))
	rec = postFeedback(h, prefix+pad+`"}`)
	if rec.Code == http.StatusRequestEntityTooLarge {
		t.Fatal("body at the limit was rejected as too large")
	}
}

func TestFeedbackNotFound(t *testing.T) {
	h := newServer(t, nil)
	for _, p := range []string{
		"/api/feedback/01ARZ3NDEKTSV4RRFFQ69G5FAV",
		"/api/feedback/01ARZ3NDEKTSV4RRFFQ69G5FAV/screenshot.png",
		"/api/feedback/..%2f..%2fetc",
		"/api/feedback/not-an-id",
	} {
		if rec := do(h, "GET", p, nil); rec.Code != 404 {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
	// A bundle with no screenshot has no screenshot.png.
	rec := postFeedback(h, validBody)
	var c struct{ ID string }
	_ = json.Unmarshal(rec.Body.Bytes(), &c)
	if rec := do(h, "GET", "/api/feedback/"+c.ID+"/screenshot.png", nil); rec.Code != 404 {
		t.Errorf("screenshot of bundle without one = %d, want 404", rec.Code)
	}
}

func TestUnknownAPIPathIsJSON404(t *testing.T) {
	rec := do(newServer(t, fstest.MapFS{"index.html": {Data: []byte("x")}}), "GET", "/api/nope", nil)
	if rec.Code != 404 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("status=%d type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h := newServer(t, fstest.MapFS{"index.html": {Data: []byte("x")}})
	if rec := do(h, "DELETE", "/api/feedback", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE /api/feedback = %d", rec.Code)
	}
	if rec := do(h, "POST", "/", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST / = %d", rec.Code)
	}
}
