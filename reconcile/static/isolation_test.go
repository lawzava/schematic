package static

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

func siteAt(key string, source map[string]string) compile.Resource {
	r := site(source)
	r.Key, r.Owner = key, strings.SplitN(key, "/", 2)[0]
	return r
}

func noHostPath(t *testing.T, a *Adapter, msg string) {
	t.Helper()
	for _, p := range []string{a.opts.RootDir, a.opts.ArtifactsDir, filepath.Dir(a.opts.RootDir)} {
		if strings.Contains(msg, p) {
			t.Fatalf("message shows host path %q: %q", p, msg)
		}
	}
}

// Issue #65: one broken site does not stop the plan of the others, and its
// error names no host path.
func TestM13PlanIsolatesFailingSite(t *testing.T) {
	var logs bytes.Buffer
	a := fixture(t, func(o *Options) { o.Logger = slog.New(slog.NewTextHandler(&logs, nil)) })
	good := siteAt("good/site", map[string]string{"type": "zip", "upload": upload(t, a, zipData(t, "index.html", "good", 0644))})
	sum := sha256.Sum256([]byte("never uploaded"))
	bad := siteAt("bad/site", map[string]string{"type": "zip", "upload": hex.EncodeToString(sum[:])})

	p, err := a.Plan(context.Background(), "draft", []compile.Resource{good, bad})
	var re reconcile.ResourceErrors
	if !errors.As(err, &re) || len(re) != 1 || re["bad/site"] == nil {
		t.Fatalf("plan error = %v, want ResourceErrors for bad/site only", err)
	}
	noHostPath(t, a, err.Error())
	if !strings.Contains(re["bad/site"].Error(), "was not found") {
		t.Fatalf("message = %q", re["bad/site"].Error())
	}
	// The server log keeps the host path.
	if !strings.Contains(logs.String(), a.opts.ArtifactsDir) || !strings.Contains(logs.String(), "bad/site") {
		t.Fatalf("server log = %q, want the failing path and key", logs.String())
	}
	if len(p.Steps) != 1 || p.Steps[0].Key != "good/site" || p.Guard == "" {
		t.Fatalf("plan = %+v, want the good site's deploy", p)
	}
	if err := a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	dir, _ := a.SiteDir("draft", "good/site")
	if b, err := os.ReadFile(filepath.Join(dir, "index.html")); err != nil || string(b) != "good" {
		t.Fatalf("good site = %q, %v", b, err)
	}
	// A deployed site whose source breaks later is not removed.
	broken := good
	broken.Spec = bad.Spec
	p, err = a.Plan(context.Background(), "draft", []compile.Resource{broken})
	if !errors.As(err, &re) || len(p.Steps) != 0 {
		t.Fatalf("plan = %+v, %v; want no step and a resource error", p, err)
	}
}

// Issue #65: in draft one site that fails to activate leaves the others
// applied; in prod Apply still stops at the first failure (promote is
// all-or-nothing), as before.
func TestM13ApplyIsolatesFailingSiteInDraftOnly(t *testing.T) {
	for _, env := range []string{"draft", "prod"} {
		t.Run(env, func(t *testing.T) {
			a := fixture(t, func(o *Options) { o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil)) })
			badID := upload(t, a, zipData(t, "index.html", "bad", 0644))
			bad := siteAt("a/site", map[string]string{"type": "zip", "upload": badID})
			good := siteAt("b/site", map[string]string{"type": "zip", "upload": upload(t, a, zipData(t, "index.html", "good", 0644))})
			p, err := a.Plan(context.Background(), env, []compile.Resource{bad, good})
			if err != nil || len(p.Steps) != 2 || p.Steps[0].Key != "a/site" {
				t.Fatalf("plan = %+v, %v", p, err)
			}
			// The first site's artifact disappears between plan and apply.
			for _, f := range []string{filepath.Join(a.opts.RootDir, "cache", badID), filepath.Join(a.opts.ArtifactsDir, badID)} {
				if err := os.Remove(f); err != nil {
					t.Fatal(err)
				}
			}
			err = a.Apply(context.Background(), env, p, false)
			if err == nil {
				t.Fatal("apply succeeded with a missing artifact")
			}
			noHostPath(t, a, err.Error())
			dir, _ := a.SiteDir(env, "b/site")
			_, statErr := os.Stat(filepath.Join(dir, "index.html"))
			var re reconcile.ResourceErrors
			switch env {
			case "draft":
				if !errors.As(err, &re) || len(re) != 1 || re["a/site"] == nil {
					t.Fatalf("draft apply error = %v, want ResourceErrors for a/site", err)
				}
				if statErr != nil {
					t.Fatalf("draft: the good site was not applied: %v", statErr)
				}
			case "prod":
				if errors.As(err, &re) {
					t.Fatalf("prod apply error = %v, want a plain error", err)
				}
				if statErr == nil {
					t.Fatal("prod: a site after the failed one was activated")
				}
			}
		})
	}
}
