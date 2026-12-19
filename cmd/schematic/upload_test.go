package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/api"
	"github.com/lawzava/schematic/model"
)

// uploadZip posts a zip to url as the user and returns the status and body.
func (e *draftEnv) uploadZip(url string, body []byte) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/zip")
	req.Header.Set(api.HeaderActorType, "user")
	req.Header.Set(api.HeaderActorSession, "tab-upload")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func siteZip(t *testing.T, page string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("index.html")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, page)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Issue #64 oracle: upload a zip, set it as the source, and the draft serves
// it at /draft/<frontend>/ with /config.json. The upload endpoint lives on the
// editor listener only, never on the served-apps listener.
func TestM13ZipUploadServesDraft(t *testing.T) {
	e := newDraftEnv(t)
	uploads := e.ui.URL + "/api/projects/" + e.app.project + "/artifacts"
	raw := siteZip(t, "<h1>uploaded shop</h1>")

	code, body := e.uploadZip(uploads, raw)
	var got struct {
		ID   string `json:"id"`
		Size int64  `json:"size"`
	}
	if code != http.StatusCreated || json.Unmarshal([]byte(body), &got) != nil || len(got.ID) != 64 || got.Size != int64(len(raw)) {
		t.Fatalf("upload = %d %s", code, body)
	}
	if info, err := os.Stat(filepath.Join(e.dir, artifactsDir, got.ID)); err != nil || info.Mode().Perm() != 0400 {
		t.Fatalf("stored artifact: %v %v", info, err)
	}
	if code, again := e.uploadZip(uploads, raw); code != http.StatusOK || !strings.Contains(again, got.ID) {
		t.Fatalf("repeat upload = %d %s", code, again)
	}

	e.apply(model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(got.ID)})
	e.waitFor("applied", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == 1
	})
	if code, page, _ := e.get(e.apps + "/draft/web/"); code != 200 || !strings.Contains(page, "<h1>uploaded shop</h1>") {
		t.Fatalf("site = %d %q", code, page)
	}
	if code, cfg, _ := e.get(e.apps + "/draft/web/config.json"); code != 200 || !strings.Contains(cfg, `"dataApiBase"`) {
		t.Fatalf("config.json = %d %q", code, cfg)
	}

	// Not on the served-apps listener.
	other := siteZip(t, "<h1>via apps</h1>")
	if code, _ := e.uploadZip(e.apps+"/api/projects/"+e.app.project+"/artifacts", other); code < 400 {
		t.Fatalf("upload through the apps listener = %d", code)
	}
	entries, _ := os.ReadDir(filepath.Join(e.dir, artifactsDir))
	if len(entries) != 1 || entries[0].Name() != got.ID {
		t.Fatalf("artifacts = %v, want only %s", entries, got.ID)
	}
}

// Issue #64: the -max-upload-mb limit reaches the endpoint, and a non-zip is
// refused.
func TestM13ZipUploadLimitAndType(t *testing.T) {
	e := newDraftEnvWith(t, func(c *config) { c.MaxUploadBytes = 1 << 20 })
	uploads := e.ui.URL + "/api/projects/" + e.app.project + "/artifacts"
	if code, body := e.uploadZip(uploads, make([]byte, 1<<20+1)); code != http.StatusRequestEntityTooLarge || !strings.Contains(body, "1 MB") {
		t.Fatalf("oversize = %d %s", code, body)
	}
	if code, body := e.uploadZip(uploads, []byte("<html>not a zip</html>")); code != http.StatusUnsupportedMediaType {
		t.Fatalf("not a zip = %d %s", code, body)
	}
}
