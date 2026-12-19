package static

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

func TestM13ConcurrentAdaptersRejectStaleGuard(t *testing.T) {
	a := fixture(t, nil)
	b, err := New(a.opts)
	if err != nil {
		t.Fatal(err)
	}
	// A large tree keeps both unprotected Apply calls in extraction together.
	raw := zipMany(t, 300)
	id := upload(t, a, raw)
	r := site(map[string]string{"type": "zip", "upload": id})
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for _, adapter := range []*Adapter{a, b} {
		go func(a *Adapter) { ready.Done(); <-start; results <- a.Apply(context.Background(), "draft", p, false) }(adapter)
	}
	ready.Wait()
	close(start)
	wins, stale := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			wins++
		} else if strings.Contains(err.Error(), "stale") {
			stale++
		} else {
			t.Fatal(err)
		}
	}
	if wins != 1 || stale != 1 {
		t.Fatalf("wins=%d stale=%d, want one each", wins, stale)
	}
}

type applyProcessFixture struct {
	Root, Artifacts string
	Plan            reconcile.Plan
}

func TestM13ApplyProcessHelper(t *testing.T) {
	name := os.Getenv("SCHEMATIC_STATIC_APPLY_FIXTURE")
	if name == "" {
		return
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var fixture applyProcessFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{RootDir: fixture.Root, ArtifactsDir: fixture.Artifacts})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("ready")
	var start string
	if _, err := fmt.Fscan(os.Stdin, &start); err != nil {
		t.Fatal(err)
	}
	err = a.Apply(context.Background(), "draft", fixture.Plan, false)
	if err == nil {
		fmt.Println("applied")
	} else if strings.Contains(err.Error(), "stale") {
		fmt.Println("stale")
	} else {
		t.Fatal(err)
	}
}

func TestM13ApplyAcrossProcesses(t *testing.T) {
	a := fixture(t, nil)
	id := upload(t, a, zipMany(t, 300))
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(applyProcessFixture{a.opts.RootDir, a.opts.ArtifactsDir, p})
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "apply.json")
	if err := os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var children []*exec.Cmd
	var readers []*bufio.Reader
	var starters []io.WriteCloser
	for range 2 {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestM13ApplyProcessHelper$")
		cmd.Env = append(os.Environ(), "SCHEMATIC_STATIC_APPLY_FIXTURE="+name)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		reader := bufio.NewReader(stdout)
		if ready, err := reader.ReadString('\n'); err != nil || ready != "ready\n" {
			t.Fatalf("child not ready: %q %v stderr=%s", ready, err, stderr.String())
		}
		children = append(children, cmd)
		readers = append(readers, reader)
		starters = append(starters, stdin)
	}
	for _, start := range starters {
		if _, err := io.WriteString(start, "go\n"); err != nil {
			t.Fatal(err)
		}
		_ = start.Close()
	}
	wins, stale := 0, 0
	for i, cmd := range children {
		out, err := io.ReadAll(readers[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child failed: %v %s", err, out)
		}
		if strings.Contains(string(out), "applied\n") {
			wins++
		}
		if strings.Contains(string(out), "stale\n") {
			stale++
		}
	}
	if wins != 1 || stale != 1 {
		t.Fatalf("process wins=%d stale=%d", wins, stale)
	}
}

func TestM13ApplyHonorsEnvironmentFlock(t *testing.T) {
	a := fixture(t, nil)
	id := upload(t, a, zipData(t, "index.html", "locked", 0644))
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.opts.RootDir, "draft")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- a.Apply(ctx, "draft", p, false) }()
	select {
	case err := <-result:
		if ctx.Err() == nil || err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
			t.Fatalf("Apply bypassed flock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Apply did not honor cancellation while locked")
	}
	stable, _ := a.SiteDir("draft", "front/site")
	if _, err := os.Lstat(stable); !os.IsNotExist(err) {
		t.Fatalf("activation while locked: %v", err)
	}
}

func TestM13DestructivePlanRequiresConfirmation(t *testing.T) {
	a := fixture(t, nil)
	p, err := a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Steps = []reconcile.Step{{Key: "synthetic", Action: "future-delete", Safety: reconcile.Destructive}}
	err = a.Apply(context.Background(), "draft", p, false)
	if err == nil || !strings.Contains(err.Error(), "requires explicit confirmation") {
		t.Fatalf("missing core destructive check: %v", err)
	}
	// Confirmation only opens the safety gate. Unknown actions remain invalid.
	err = a.Apply(context.Background(), "draft", p, true)
	if err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("confirmed malformed plan: %v", err)
	}
}

func zipMany(t *testing.T, count int) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := range count {
		f, err := z.Create(fmt.Sprintf("file-%04d", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte("asset")); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestM13GenerationCollectionAndRemoval(t *testing.T) {
	a := fixture(t, nil)
	root := a.siteRoot("draft", "front/site")
	generations := filepath.Join(root, "generations")
	var targets, artifacts []string
	for i := range 4 {
		if i == 2 {
			if err := os.MkdirAll(filepath.Join(generations, ".stage-crashed", "tree"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		body := fmt.Sprintf("version-%d", i)
		id := upload(t, a, zipData(t, "index.html", body, 0644))
		artifacts = append(artifacts, id)
		deploy(t, a, site(map[string]string{"type": "zip", "upload": id}))
		target, err := os.Readlink(filepath.Join(root, "active"))
		if err != nil {
			t.Fatal(err)
		}
		targets = append(targets, target)
		entries, err := os.ReadDir(generations)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != min(i+1, 2) {
			t.Fatalf("after activation %d: generation count=%d, want %d", i, len(entries), min(i+1, 2))
		}
		if got := readSite(t, a); got != body {
			t.Fatalf("active=%q", got)
		}
		if i > 0 {
			raw, err := os.ReadFile(filepath.Join(root, targets[i-1], "index.html"))
			if err != nil || string(raw) != fmt.Sprintf("version-%d", i-1) {
				t.Fatalf("previous generation lost: %q %v", raw, err)
			}
		}
	}
	// A rejected stage must not consume retention slots or leave failed output.
	id := upload(t, a, zipData(t, "a/../../escape", "bad", 0644))
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), "draft", p, false); err == nil {
		t.Fatal("invalid archive activated")
	}
	entries, err := os.ReadDir(generations)
	if err != nil || len(entries) != 2 {
		t.Fatalf("failed stage remained: %v %v", entries, err)
	}
	p, err = a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("removed site trees remain: %v", err)
	}
	for _, id := range artifacts {
		if _, err := os.Stat(filepath.Join(a.opts.RootDir, "cache", id)); err != nil {
			t.Fatalf("removed source artifact %s: %v", id, err)
		}
	}
}

func TestM13CacheSizeAndLRU(t *testing.T) {
	raws := [][]byte{zipData(t, "index.html", "A", 0644), zipData(t, "index.html", "B", 0644), zipData(t, "index.html", "C", 0644)}
	limit := int64(2 * max(len(raws[0]), len(raws[1]), len(raws[2])))
	a := fixture(t, func(o *Options) { o.MaxCacheBytes = limit })
	ids := make([]string, 3)
	plans := make([]reconcile.Plan, 3)
	for i := range 2 {
		ids[i] = upload(t, a, raws[i])
		var err error
		plans[i], err = a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": ids[i]})})
		if err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(int64(i+1), 0)
		if err := os.Chtimes(filepath.Join(a.opts.RootDir, "cache", ids[i]), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	// Reading A during activation makes B the least recently used artifact.
	if err := a.Apply(context.Background(), "draft", plans[0], false); err != nil {
		t.Fatal(err)
	}
	ids[2] = upload(t, a, raws[2])
	if _, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": ids[2]})}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.opts.RootDir, "cache", ids[1])); !os.IsNotExist(err) {
		t.Fatalf("LRU artifact B remains: %v", err)
	}
	for _, i := range []int{0, 2} {
		if _, err := os.Stat(filepath.Join(a.opts.RootDir, "cache", ids[i])); err != nil {
			t.Fatalf("recent artifact removed: %v", err)
		}
	}
	var total int64
	entries, err := os.ReadDir(filepath.Join(a.opts.RootDir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !validSHA(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	if total > limit {
		t.Fatalf("cache bytes=%d limit=%d", total, limit)
	}
	if _, err := a.cache(context.Background(), strings.NewReader(strings.Repeat("x", int(limit+1)))); err == nil {
		t.Fatal("single artifact larger than cache limit accepted")
	}
}

func TestM13NegativeCacheLimit(t *testing.T) {
	root := t.TempDir()
	if _, err := New(Options{RootDir: root, ArtifactsDir: filepath.Join(root, "uploads"), MaxCacheBytes: -1}); err == nil {
		t.Fatal("negative cache limit accepted")
	}
}
