package static

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type source struct {
	Type   string `json:"type"`
	Upload string `json:"upload,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Dir    string `json:"dir,omitempty"`
	URL    string `json:"url,omitempty"`
	Asset  string `json:"asset,omitempty"`
}
type siteSpec struct {
	Source     source   `json:"source"`
	ConfigPath string   `json:"configPath"`
	ConfigKeys []string `json:"configKeys"`
}

func validSHA(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && strings.ToLower(s) == s
}
func httpsURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "\\\r\n\t ") {
		return fmt.Errorf("source URL must use HTTPS without credentials")
	}
	return nil
}
func relativeDir(s string) bool {
	if s == "" || strings.ContainsAny(s, "\\:\x00") || path.IsAbs(s) {
		return false
	}
	for _, p := range strings.Split(s, "/") {
		if p == ".." {
			return false
		}
	}
	return true
}
func (a *Adapter) parseSpec(raw []byte) (siteSpec, error) {
	var spec siteSpec
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(&spec); err != nil {
		return spec, err
	}
	if spec.ConfigPath != "" && spec.ConfigPath != "/config.json" {
		return spec, fmt.Errorf("static: config path must be /config.json")
	}
	seen := map[string]bool{}
	for _, k := range spec.ConfigKeys {
		if k == "" || seen[k] {
			return spec, fmt.Errorf("static: config keys must be unique names")
		}
		seen[k] = true
	}
	s := spec.Source
	switch s.Type {
	case "zip":
		if !validSHA(s.Upload) || s.Repo != "" || s.Ref != "" || s.Dir != "" || s.URL != "" || s.Asset != "" {
			return spec, fmt.Errorf("static: zip upload must be a SHA-256 artifact ID")
		}
	case "release":
		if err := httpsURL(s.URL); err != nil {
			return spec, err
		}
		if s.Upload != "" || s.Repo != "" || s.Ref != "" || s.Dir != "" {
			return spec, fmt.Errorf("static: invalid release source")
		}
	case "git":
		err := httpsURL(s.Repo)
		u, _ := url.Parse(s.Repo)
		if err != nil && !(a.allowFile && u != nil && u.Scheme == "file" && u.User == nil && u.Host == "") {
			return spec, err
		}
		if s.Ref == "" || !relativeDir(s.Dir) || s.Upload != "" || s.URL != "" || s.Asset != "" {
			return spec, fmt.Errorf("static: git requires a ref and relative directory without '..'")
		}
	default:
		return spec, fmt.Errorf("static: unknown source type")
	}
	return spec, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
func copyLimited(ctx context.Context, w io.Writer, r io.Reader, max int64) (int64, error) {
	n, err := io.Copy(w, io.LimitReader(contextReader{ctx, r}, max+1))
	if err != nil {
		return n, err
	}
	if n > max {
		return n, fmt.Errorf("static: size limit exceeded")
	}
	return n, nil
}
func digestReader(ctx context.Context, r io.Reader, max int64) (string, error) {
	h := sha256.New()
	if _, err := copyLimited(ctx, h, r, max); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (a *Adapter) httpClient() (*http.Client, error) {
	client := *a.opts.HTTPClient
	tr, err := a.networkTransport()
	if err != nil {
		return nil, err
	}
	client.Transport = tr
	prior := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := httpsURL(req.URL.String()); err != nil {
			return err
		}
		if len(via) >= 10 {
			return fmt.Errorf("static: too many redirects")
		}
		if prior != nil {
			return prior(req, via)
		}
		return nil
	}
	return &client, nil
}
func (a *Adapter) resolve(ctx context.Context, s source) (string, string, error) {
	if s.Type == "git" {
		return a.resolveGit(ctx, s)
	}
	var r io.ReadCloser
	if s.Type == "zip" {
		name := filepath.Join(a.opts.ArtifactsDir, s.Upload)
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			return "", "", fmt.Errorf("static: upload %s was not found: %w", s.Upload, err)
		}
		if err != nil {
			return "", "", err
		}
		if !info.Mode().IsRegular() {
			return "", "", fmt.Errorf("upload must be a regular file")
		}
		f, err := os.Open(name)
		if err != nil {
			return "", "", err
		}
		r = f
	} else {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
		if err != nil {
			return "", "", err
		}
		client, err := a.httpClient()
		if err != nil {
			return "", "", err
		}
		defer client.CloseIdleConnections()
		resp, err := client.Do(req)
		if err != nil {
			return "", "", err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return "", "", fmt.Errorf("release returned HTTP %d", resp.StatusCode)
		}
		if resp.ContentLength > a.opts.MaxArchiveBytes {
			resp.Body.Close()
			return "", "", fmt.Errorf("static: archive size limit exceeded")
		}
		r = resp.Body
	}
	defer r.Close()
	digest, err := a.cache(ctx, r)
	if err != nil {
		return "", "", err
	}
	if s.Type == "zip" && digest != s.Upload {
		return "", "", fmt.Errorf("upload SHA-256 mismatch")
	}
	return digest, digest, nil
}
func (a *Adapter) cache(ctx context.Context, r io.Reader) (string, error) {
	dir := filepath.Join(a.opts.RootDir, "cache")
	f, err := os.CreateTemp(dir, ".download-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	if _, err = copyLimited(ctx, io.MultiWriter(f, h), r, min(a.opts.MaxArchiveBytes, a.opts.MaxCacheBytes)); err != nil {
		return "", err
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	unlock, err := lockFile(ctx, filepath.Join(dir, ".lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	if err = os.Rename(f.Name(), filepath.Join(dir, digest)); err != nil {
		return "", err
	}
	// Timestamp publication under the cache lock, rather than download start.
	if err = touchCached(filepath.Join(dir, digest)); err != nil {
		return "", err
	}
	if err = a.collectCache(digest); err != nil {
		return "", err
	}
	return digest, nil
}
