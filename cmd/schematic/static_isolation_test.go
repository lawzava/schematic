package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// Issue #65 oracle: one valid and one broken frontend. The valid one reaches
// applied and is served; the broken one shows failed with a message that
// contains no host path.
func TestM26StaticFailureIsolatedPerBlock(t *testing.T) {
	e := newDraftEnv(t)
	good := e.zipArtifact("<h1>good</h1>")
	// A well-formed artifact ID that was never uploaded: the fetch fails.
	sum := sha256.Sum256([]byte("never uploaded"))
	missing := hex.EncodeToString(sum[:])
	res := e.apply(
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(good)},
		model.NodeAdd{Kind: "frontend", Slug: "broken", Config: frontendConfig(missing)},
	)
	web, broken := res.IDs[0], res.IDs[1]

	e.waitFor("the valid frontend applied and the broken one failed", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		var okWeb, failedBroken bool
		for _, b := range st.Blocks {
			okWeb = okWeb || b.ID == web && b.State == "applied"
			failedBroken = failedBroken || b.ID == broken && b.State == "failed"
		}
		return st.Revision == 1 && okWeb && failedBroken
	})
	if code, body, _ := e.get(e.apps + "/draft/web/"); code != 200 || !strings.Contains(body, "<h1>good</h1>") {
		t.Fatalf("valid frontend = %d %q, want its page", code, body)
	}
	st := e.app.draft.loop.Status()
	if st.State != "failed" {
		t.Fatalf("draft state = %s, want failed while a block fails", st.State)
	}
	for _, b := range st.Blocks {
		if b.ID != broken {
			continue
		}
		if b.Message == "" {
			t.Fatal("broken frontend has no message")
		}
		for _, p := range []string{e.dir, os.TempDir(), artifactsDir + "/", sitesDir + "/"} {
			if strings.Contains(b.Message, p) {
				t.Fatalf("broken frontend message shows a host path (%q): %q", p, b.Message)
			}
		}
		t.Logf("broken frontend message: %q", b.Message)
	}
}
