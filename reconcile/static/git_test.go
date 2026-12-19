package static

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
	"github.com/lawzava/schematic/compile"
)

func TestM13GitExactRefAndSourceTreeUnchanged(t *testing.T) {
	root := t.TempDir()
	repo, err := git.PlainInit(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, "dist"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "dist", "index.html"), []byte("first\x00\xff"), 0600); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = wt.Add("dist/index.html"); err != nil {
		t.Fatal(err)
	}
	sig := &object.Signature{Name: "fixture", When: time.Unix(1, 0)}
	first, err := wt.Commit("first", &git.CommitOptions{Author: sig})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.CreateTag("v1", first, &git.CreateTagOptions{Tagger: sig, Message: "release"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "dist", "index.html"), []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = wt.Add("dist/index.html"); err != nil {
		t.Fatal(err)
	}
	if _, err = wt.Commit("second", &git.CommitOptions{Author: sig}); err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	before, err := digestTree(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	// Git tests run with no external binaries available, including upload-pack.
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct{ ref, want string }{{first.String(), "first\x00\xff"}, {"v1", "first\x00\xff"}, {head.Name().Short(), "second"}, {string(plumbing.HEAD), "second"}} {
		t.Run(tc.ref, func(t *testing.T) {
			a := fixture(t, nil)
			r := site(map[string]string{"type": "git", "repo": (&url.URL{Scheme: "file", Path: root}).String(), "ref": tc.ref, "dir": "dist"})
			if _, err := a.Plan(context.Background(), "draft", []compile.Resource{r}); err == nil {
				t.Fatal("production accepted file URL")
			}
			a.allowFile = true
			a.gitTransport = server.NewClient(server.MapLoader{(&url.URL{Scheme: "file", Path: root}).String(): repo.Storer})
			deploy(t, a, r)
			if got := readSite(t, a); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
			expected := t.TempDir()
			if err := os.WriteFile(filepath.Join(expected, "index.html"), []byte(tc.want), 0600); err != nil {
				t.Fatal(err)
			}
			sourceDigest, err := digestTree(context.Background(), expected)
			if err != nil {
				t.Fatal(err)
			}
			observed, err := a.Observe(context.Background(), "draft")
			if err != nil {
				t.Fatal(err)
			}
			var spec struct{ TreeDigest string }
			if err = json.Unmarshal(observed[0].Spec, &spec); err != nil {
				t.Fatal(err)
			}
			if spec.TreeDigest != sourceDigest {
				t.Fatalf("tree digest changed: source=%s deployed=%s", sourceDigest, spec.TreeDigest)
			}
			p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
			if err != nil || len(p.Steps) != 0 {
				t.Fatalf("unchanged git plan: %+v %v", p, err)
			}
		})
	}
	after, err := digestTree(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("write inside source repository")
	}
}
