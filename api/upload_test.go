package api

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/lawzava/schematic/reconcile/static"
	"github.com/lawzava/schematic/ui/uploadmodel"
)

func uploadServer(t *testing.T, max int64) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	a, err := static.New(static.Options{RootDir: filepath.Join(dir, "sites"), ArtifactsDir: filepath.Join(dir, "artifacts"), MaxArchiveBytes: max})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Config{Version: "test", DefaultProject: "p1", Artifacts: a}))
	t.Cleanup(srv.Close)
	return srv, filepath.Join(dir, "artifacts")
}

func zipOf(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(f, body)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// postUpload sends body as a user (or the given actor type) and returns the
// status and the decoded answer.
func postUpload(t *testing.T, url string, body []byte, actor, session string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/zip")
	if actor != "" {
		req.Header.Set(HeaderActorType, actor)
	}
	if session != "" {
		req.Header.Set(HeaderActorSession, session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("answer %d is not JSON: %q", resp.StatusCode, raw)
	}
	return resp.StatusCode, out
}

// Issue #64: a user uploads a zip; the answer names its SHA-256 and size; the
// same bytes again answer 200 with the same ID.
func TestUploadArtifactStoresByDigest(t *testing.T) {
	srv, dir := uploadServer(t, 0)
	url := srv.URL + "/api/projects/p1/artifacts"
	raw := zipOf(t, "index.html", "<h1>hi</h1>")
	sum := sha256.Sum256(raw)
	id := hex.EncodeToString(sum[:])

	code, out := postUpload(t, url, raw, "user", "tab-1")
	if code != http.StatusCreated || out["id"] != id || out["size"] != float64(len(raw)) {
		t.Fatalf("upload = %d %v, want 201 id %s size %d", code, out, id, len(raw))
	}
	if got, err := os.ReadFile(filepath.Join(dir, id)); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("stored = %v", err)
	}
	code, out = postUpload(t, url, raw, "user", "tab-2")
	if code != http.StatusOK || out["id"] != id || out["size"] != float64(len(raw)) {
		t.Fatalf("repeat = %d %v, want 200 with the same id", code, out)
	}
}

// Issue #64: only a user with a session uploads, only for the default
// project; a non-zip body and an oversize body are refused before anything is
// stored.
func TestUploadArtifactRefusals(t *testing.T) {
	srv, dir := uploadServer(t, 2048)
	url := srv.URL + "/api/projects/p1/artifacts"
	raw := zipOf(t, "index.html", "x")
	for _, tc := range []struct {
		name, url, actor, session string
		body                      []byte
		code                      int
		errCode                   string
	}{
		{"no actor", url, "", "", raw, 400, "invalid"},
		{"user without session", url, "user", "", raw, 400, "invalid"},
		{"agent", url, "agent", "a1", raw, 403, "forbidden_actor"},
		{"llm", url, "llm", "l1", raw, 403, "forbidden_actor"},
		{"other project", srv.URL + "/api/projects/p2/artifacts", "user", "s", raw, 404, "not_found"},
		{"not a zip", url, "user", "s", []byte("<html>hello</html>"), 415, "not_zip"},
		{"empty", url, "user", "s", nil, 415, "not_zip"},
		{"too large", url, "user", "s", bytes.Repeat([]byte("PK"), 2000), 413, "too_large"},
	} {
		code, out := postUpload(t, tc.url, tc.body, tc.actor, tc.session)
		if code != tc.code || out["code"] != tc.errCode || out["error"] == "" {
			t.Errorf("%s: %d %v, want %d %s", tc.name, code, out, tc.code, tc.errCode)
		}
	}
	// A body that lies about its length is still cut at the limit.
	req, _ := http.NewRequest("POST", url, io.MultiReader(bytes.NewReader(raw), bytes.NewReader(make([]byte, 4096))))
	req.ContentLength = -1
	req.Header.Set(HeaderActorType, "user")
	req.Header.Set(HeaderActorSession, "s")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 413 {
		t.Fatalf("chunked oversize = %d, want 413", resp.StatusCode)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("refused uploads left files: %v", entries)
	}
}

// Review F1: a zip over the deploy's file count is refused at upload with its
// own code, not stored.
func TestUploadArtifactZipLimits(t *testing.T) {
	dir := t.TempDir()
	a, err := static.New(static.Options{RootDir: filepath.Join(dir, "sites"), ArtifactsDir: filepath.Join(dir, "artifacts"), MaxFiles: 2})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Config{Version: "test", DefaultProject: "p1", Artifacts: a}))
	defer srv.Close()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, n := range []string{"a", "b", "c"} {
		if _, err := w.Create(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	code, out := postUpload(t, srv.URL+"/api/projects/p1/artifacts", b.Bytes(), "user", "s")
	if code != http.StatusUnprocessableEntity || out["code"] != "zip_limits" {
		t.Fatalf("3 files at MaxFiles 2 = %d %v", code, out)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "artifacts")); len(entries) != 0 {
		t.Fatalf("refused upload stored %v", entries)
	}
}

// The canvas sends the actor in the headers this endpoint reads.
func TestUploadArtifactHeadersMatchCanvas(t *testing.T) {
	if uploadmodel.HeaderActorType != HeaderActorType || uploadmodel.HeaderActorSession != HeaderActorSession || uploadmodel.URLSuffix != "/artifacts" {
		t.Fatal("ui/uploadmodel and api disagree on the upload request")
	}
}

// Without an artifact store the endpoint does not exist.
func TestUploadArtifactAbsentWithoutStore(t *testing.T) {
	srv := httptest.NewServer(New(Config{Version: "test", DefaultProject: "p1"}))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/projects/p1/artifacts", "application/zip", bytes.NewReader(zipOf(t, "a", "b")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("upload without a store = %d", resp.StatusCode)
	}
}
