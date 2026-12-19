package static

import (
	"archive/tar"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// Record the entire surrounding sandbox, including contents and entry types.
// Only the extraction target may change, even when rejection follows writes.
func outsideTree(t *testing.T, sandbox, target string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(sandbox, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == target {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(sandbox, name)
		if err != nil {
			return err
		}
		value := d.Type().String()
		if d.Type().IsRegular() {
			raw, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			value += ":" + hash(raw)
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(name)
			if err != nil {
				return err
			}
			value += ":" + link
		}
		out[rel] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertRejectedSiteContained(t *testing.T, a *Adapter, before map[string]string) {
	t.Helper()
	if after := outsideTree(t, filepath.Dir(a.opts.RootDir), a.opts.RootDir); !maps.Equal(before, after) {
		t.Errorf("rejected archive changed surrounding tree: %v", after)
	}
	// Downloads and the empty deployment scaffolding are the only allowed
	// writes outside the discarded target. Detect escaped files/directories too.
	allowedDirs := map[string]bool{".": true, "draft": true, filepath.Join("draft", hash([]byte("front/site"))): true,
		filepath.Join("draft", hash([]byte("front/site")), "generations"): true}
	err := filepath.WalkDir(a.opts.RootDir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(a.opts.RootDir, name)
		if err != nil {
			return err
		}
		if rel == "cache" {
			return filepath.SkipDir
		}
		if d.IsDir() && allowedDirs[rel] || rel == filepath.Join("draft", ".lock") && d.Type().IsRegular() {
			return nil
		}
		return fmt.Errorf("unexpected output outside rejected target: %s", rel)
	})
	if err != nil {
		t.Error(err)
	}
}

func TestM13RejectedArchiveCannotWriteOutsideTarget(t *testing.T) {
	a := fixture(t, nil)
	for _, format := range []string{"zip", "tar"} {
		for _, name := range []string{"../escape", "a/../../escape", `..\escape`, `a\..\..\escape`, `C:\escape`, "absolute"} {
			t.Run(format+"/"+name, func(t *testing.T) {
				sandbox := t.TempDir()
				target := filepath.Join(sandbox, "target")
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
				entry := name
				if name == "absolute" {
					entry = filepath.Join(sandbox, "escape")
				}
				raw := zipData(t, entry, "unsafe", 0644)
				if format == "tar" {
					raw = tarData(t, entry, "unsafe", tar.TypeReg)
				}
				archive := filepath.Join(sandbox, "archive")
				if err := os.WriteFile(archive, raw, 0600); err != nil {
					t.Fatal(err)
				}
				before := outsideTree(t, sandbox, target)
				f, err := os.Open(archive)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if err := a.unpack(context.Background(), f, target, format == "zip"); err == nil {
					t.Fatal("unsafe archive accepted")
				}
				if after := outsideTree(t, sandbox, target); !maps.Equal(before, after) {
					t.Fatalf("outside target changed: before=%v after=%v", before, after)
				}
			})
		}
	}
	for _, typ := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo} {
		t.Run(fmt.Sprintf("tar/type-%d", typ), func(t *testing.T) {
			sandbox := t.TempDir()
			target := filepath.Join(sandbox, "target")
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(sandbox, "archive")
			if err := os.WriteFile(archive, tarData(t, "special", "", typ), 0600); err != nil {
				t.Fatal(err)
			}
			before := outsideTree(t, sandbox, target)
			f, err := os.Open(archive)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := a.unpack(context.Background(), f, target, false); err == nil {
				t.Fatal("special entry accepted")
			}
			if after := outsideTree(t, sandbox, target); !maps.Equal(before, after) {
				t.Fatalf("outside target changed: %v", after)
			}
			entries, err := os.ReadDir(target)
			if err != nil || len(entries) != 0 {
				t.Fatalf("special entry created: %v %v", entries, err)
			}
		})
	}
}
