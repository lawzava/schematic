package static

import (
	"context"
	"errors"
	"testing"

	"github.com/lawzava/schematic/compile"
)

// A cleanup failure after the active link switched is not a failed
// deployment: the new tree is served and Apply reports success (issue #65).
func TestM13CleanupFailureAfterPublishIsNotAFailedDeployment(t *testing.T) {
	old := collect
	collect = func(string, string, string) error { return errors.New("disk trouble") }
	t.Cleanup(func() { collect = old })
	a := fixture(t, nil)
	r := site(map[string]string{"type": "zip", "upload": upload(t, a, zipData(t, "index.html", "new", 0644))})
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatalf("Apply = %v, want success: the tree is published", err)
	}
	if got := readSite(t, a); got != "new" {
		t.Fatalf("active index.html = %q", got)
	}
}
