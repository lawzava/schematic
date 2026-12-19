// Package static deploys opaque static artifacts without changing their contents.
// Public configuration is served separately by reconcile/caddy at /config.json.
package static

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

const kind = "static.site"

// Options directories belong to one project and must be private to its owner.
// Uploads are named by their lowercase SHA-256, without a suffix. Limits apply
// independently to downloaded archives and to expanded regular-file contents.
type Options struct {
	RootDir      string
	ArtifactsDir string
	HTTPClient   *http.Client
	// AllowPrivateNetworks permits private and shared address space, but never
	// loopback, link-local, unspecified, multicast, or broadcast destinations.
	AllowPrivateNetworks bool
	MaxArchiveBytes      int64
	MaxCacheBytes        int64
	MaxBytes             int64
	MaxFiles             int
	// Logger receives failures with their host paths; the errors the adapter
	// returns omit them. Default slog.Default().
	Logger *slog.Logger
}

type Adapter struct {
	opts Options
	mu   sync.Mutex
	// Only package tests enable file transport for their local git fixture.
	allowFile    bool
	gitTransport transport.Transport
	// Tests can allow their local TLS fixtures without relaxing production policy.
	testIPPolicy func(netip.Addr) error
}

var _ reconcile.Adapter = (*Adapter)(nil)

func New(o Options) (*Adapter, error) {
	if o.RootDir == "" || o.ArtifactsDir == "" {
		return nil, fmt.Errorf("static: root and artifacts directories are required")
	}
	var err error
	o.RootDir, err = filepath.Abs(o.RootDir)
	if err != nil {
		return nil, err
	}
	o.ArtifactsDir, err = filepath.Abs(o.ArtifactsDir)
	if err != nil {
		return nil, err
	}
	if o.MaxArchiveBytes == 0 {
		o.MaxArchiveBytes = 64 << 20
	}
	if o.MaxBytes == 0 {
		o.MaxBytes = 256 << 20
	}
	if o.MaxCacheBytes == 0 {
		o.MaxCacheBytes = 512 << 20
	}
	if o.MaxFiles == 0 {
		o.MaxFiles = 10000
	}
	if o.MaxArchiveBytes < 1 || o.MaxBytes < 1 || o.MaxCacheBytes < 1 || o.MaxFiles < 1 {
		return nil, fmt.Errorf("static: limits must be positive")
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: 2 * time.Minute}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if err = os.MkdirAll(filepath.Join(o.RootDir, "cache"), 0700); err != nil {
		return nil, err
	}
	return &Adapter{opts: o}, nil
}
func (a *Adapter) Kinds() []string { return []string{kind} }
func validEnv(env string) error {
	if env != "draft" && env != "prod" {
		return fmt.Errorf("static: environment must be draft or prod")
	}
	return nil
}
func hash(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func (a *Adapter) siteRoot(env, key string) string {
	return filepath.Join(a.opts.RootDir, env, hash([]byte(key)))
}

// SiteDir is a stable Caddy root. The adapter alone creates this internal
// symlink, replacing it with rename only after the complete tree is ready.
// Artifact symlinks are rejected. Old generations stay intact for open readers.
func (a *Adapter) SiteDir(env, key string) (string, error) {
	if err := validEnv(env); err != nil {
		return "", err
	}
	if key == "" {
		return "", fmt.Errorf("static: empty site key")
	}
	return filepath.Join(a.siteRoot(env, key), "active"), nil
}

type deployment struct {
	Resource   compile.Resource `json:"resource"`
	Digest     string           `json:"digest"`
	TreeDigest string           `json:"treeDigest"`
}
type update struct {
	Resource compile.Resource `json:"resource"`
	Digest   string           `json:"digest"`
	Archive  string           `json:"archive"`
}

func (a *Adapter) snapshot(ctx context.Context, env string) ([]deployment, error) {
	if err := validEnv(env); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(a.opts.RootDir, env))
	if os.IsNotExist(err) {
		return []deployment{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []deployment{}
	for _, entry := range entries {
		if entry.Name() == ".lock" {
			continue
		}
		if !entry.IsDir() {
			return nil, fmt.Errorf("static: invalid site directory")
		}
		root := filepath.Join(a.opts.RootDir, env, entry.Name())
		target, err := os.Readlink(filepath.Join(root, "active"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !filepath.IsLocal(target) || filepath.Dir(filepath.Dir(target)) != "generations" || filepath.Base(target) != "tree" {
			return nil, fmt.Errorf("static: invalid active target")
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.Dir(target), "state.json"))
		if err != nil {
			return nil, err
		}
		var d deployment
		if err = json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		if d.Resource.Kind != kind || hash([]byte(d.Resource.Key)) != entry.Name() {
			return nil, fmt.Errorf("static: invalid deployment metadata")
		}
		if _, err = os.Stat(filepath.Join(root, target)); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b deployment) int {
		if a.Resource.Key < b.Resource.Key {
			return -1
		}
		if a.Resource.Key > b.Resource.Key {
			return 1
		}
		return 0
	})
	return out, nil
}
func guard(ds []deployment) string { raw, _ := json.Marshal(ds); return hash(raw) }
func (a *Adapter) Observe(ctx context.Context, env string) (_ []compile.Resource, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	defer func() { err = a.public("observe", env, "", err) }()
	if err := validEnv(env); err != nil {
		return nil, err
	}
	// An environment never deployed has nothing to observe; do not create
	// its directory or lock file just to read it.
	if _, err := os.Stat(filepath.Join(a.opts.RootDir, env)); os.IsNotExist(err) {
		return []compile.Resource{}, nil
	}
	unlock, err := a.lockEnvironment(ctx, env)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ds, err := a.snapshot(ctx, env)
	if err != nil {
		return nil, err
	}
	out := make([]compile.Resource, 0, len(ds))
	for _, d := range ds {
		var spec map[string]any
		if err = json.Unmarshal(d.Resource.Spec, &spec); err != nil {
			return nil, err
		}
		spec["digest"] = d.Digest
		spec["treeDigest"] = d.TreeDigest
		r := d.Resource
		r.Spec, err = json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Plan resolves mutable refs/URLs to immutable content before returning. Remote
// resolution fills only the content-addressed cache, never the active site.
// Callers pass only static.site resources, as for the SQLite adapter.
//
// Each site plans on its own: a site whose spec or source fails gets no step
// (its active tree, if any, stays) and Plan returns the plan of the other
// sites with a reconcile.ResourceErrors naming the failed ones.
func (a *Adapter) Plan(ctx context.Context, env string, desired []compile.Resource) (_ reconcile.Plan, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	defer func() { err = a.public("plan", env, "", err) }()
	p := reconcile.Plan{Env: env, Steps: []reconcile.Step{}}
	unlock, err := a.lockEnvironment(ctx, env)
	if err != nil {
		return p, err
	}
	defer unlock()
	ds, err := a.snapshot(ctx, env)
	if err != nil {
		return p, err
	}
	p.Guard = guard(ds)
	current := map[string]deployment{}
	for _, d := range ds {
		current[d.Resource.Key] = d
	}
	desired = slices.Clone(desired)
	slices.SortFunc(desired, func(a, b compile.Resource) int {
		if a.Key < b.Key {
			return -1
		}
		if a.Key > b.Key {
			return 1
		}
		return 0
	})
	seen := map[string]bool{}
	failed := reconcile.ResourceErrors{}
	for _, r := range desired {
		if r.Kind != kind || r.Key == "" || seen[r.Key] {
			return p, fmt.Errorf("static: invalid or duplicate resource")
		}
		// A failed site is still desired: it is never planned for removal.
		seen[r.Key] = true
		spec, err := a.parseSpec(r.Spec)
		if err != nil {
			failed[r.Key] = a.public("plan", env, r.Key, err)
			continue
		}
		digest, archive, err := a.resolve(ctx, spec.Source)
		if err != nil {
			if ctx.Err() != nil {
				return p, ctx.Err()
			}
			failed[r.Key] = a.public("plan", env, r.Key, err)
			continue
		}
		old, ok := current[r.Key]
		if ok && old.Digest == digest {
			var oldSpec siteSpec
			if err := json.Unmarshal(old.Resource.Spec, &oldSpec); err != nil {
				return p, err
			}
			// Public config is Caddy's concern. Only a different selection
			// within the same Git commit needs another artifact activation.
			if oldSpec.Source.Type == spec.Source.Type && oldSpec.Source.Dir == spec.Source.Dir {
				continue
			}
		}
		detail, err := json.Marshal(update{Resource: r, Digest: digest, Archive: archive})
		if err != nil {
			return p, err
		}
		p.Steps = append(p.Steps, reconcile.Step{Key: r.Key, Action: "deploy", Safety: reconcile.Safe, Detail: string(detail)})
	}
	for _, d := range ds {
		if !seen[d.Resource.Key] {
			p.Steps = append(p.Steps, reconcile.Step{Key: d.Resource.Key, Action: "remove", Safety: reconcile.Disruptive})
		}
	}
	if len(failed) > 0 {
		return p, failed
	}
	return p, nil
}

// Apply activates each deploy step on its own. In draft a site that fails to
// activate keeps its old tree, the other steps still apply, and Apply returns
// a reconcile.ResourceErrors naming the failed sites. In prod Apply stops at
// the first failure, as before: a promote is all-or-nothing and must not
// activate more prod sites once it is known to fail.
func (a *Adapter) Apply(ctx context.Context, env string, p reconcile.Plan, confirmDestructive bool) (err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	defer func() { err = a.public("apply", env, "", err) }()
	if p.Env != env {
		return fmt.Errorf("static: plan environment mismatch")
	}
	if p.Destructive() && !confirmDestructive {
		return fmt.Errorf("static: destructive plan requires explicit confirmation")
	}
	unlock, err := a.lockEnvironment(ctx, env)
	if err != nil {
		return err
	}
	defer unlock()
	ds, err := a.snapshot(ctx, env)
	if err != nil {
		return err
	}
	if p.Guard == "" || p.Guard != guard(ds) {
		return fmt.Errorf("static: stale or missing plan guard")
	}
	seen := map[string]bool{}
	updates := map[string]update{}
	// Validate every step before any activation. A failed source leaves its old
	// tree untouched; this adapter's transaction boundary is one site.
	for _, s := range p.Steps {
		if s.Key == "" || seen[s.Key] {
			return fmt.Errorf("static: invalid or repeated step")
		}
		seen[s.Key] = true
		switch s.Action {
		case "remove":
			if s.Safety != reconcile.Disruptive {
				return fmt.Errorf("static: removal must be disruptive")
			}
		case "deploy":
			var u update
			if err = json.Unmarshal([]byte(s.Detail), &u); err != nil {
				return err
			}
			if s.Safety != reconcile.Safe || u.Resource.Key != s.Key || u.Resource.Kind != kind || !validSHA(u.Archive) || u.Digest == "" {
				return fmt.Errorf("static: invalid deploy step")
			}
			if _, err = a.parseSpec(u.Resource.Spec); err != nil {
				return err
			}
			updates[s.Key] = u
		default:
			return fmt.Errorf("static: unknown action %q", s.Action)
		}
	}
	failed := reconcile.ResourceErrors{}
	for _, s := range p.Steps {
		if err = ctx.Err(); err != nil {
			return err
		}
		if s.Action == "remove" {
			if err = os.RemoveAll(a.siteRoot(env, s.Key)); err != nil {
				return err
			}
			continue
		}
		if err = a.activate(ctx, env, updates[s.Key]); err != nil {
			if env != "draft" || ctx.Err() != nil {
				return fmt.Errorf("static: %s: %w", s.Key, err)
			}
			failed[s.Key] = a.public("apply", env, s.Key, err)
		}
	}
	if len(failed) > 0 {
		return failed
	}
	return nil
}
func (a *Adapter) activate(ctx context.Context, env string, u update) error {
	spec, err := a.parseSpec(u.Resource.Spec)
	if err != nil {
		return err
	}
	f, err := a.openCached(ctx, u.Archive)
	if os.IsNotExist(err) {
		pinned := spec.Source
		if pinned.Type == "git" {
			pinned.Ref = u.Digest
		}
		digest, archive, fetchErr := a.resolve(ctx, pinned)
		if fetchErr != nil {
			return fetchErr
		}
		if digest != u.Digest || archive != u.Archive {
			return fmt.Errorf("static: source changed since planning")
		}
		f, err = a.openCached(ctx, u.Archive)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	digest, err := digestReader(ctx, f, a.opts.MaxArchiveBytes)
	if err != nil {
		return err
	}
	if digest != u.Archive {
		return fmt.Errorf("cached artifact digest mismatch")
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	if (spec.Source.Type == "zip" && u.Digest != spec.Source.Upload) || (spec.Source.Type != "git" && u.Digest != u.Archive) {
		return fmt.Errorf("source digest mismatch")
	}
	root := a.siteRoot(env, u.Resource.Key)
	previous, err := os.Readlink(filepath.Join(root, "active"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	generations := filepath.Join(root, "generations")
	if err = os.MkdirAll(generations, 0700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(generations, ".stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	tree := filepath.Join(staging, "tree")
	if err = os.Mkdir(tree, 0700); err != nil {
		return err
	}
	if err = a.unpack(ctx, f, tree, spec.Source.Type == "zip"); err != nil {
		return err
	}
	treeDigest, err := digestTree(ctx, tree)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(deployment{Resource: u.Resource, Digest: u.Digest, TreeDigest: treeDigest})
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(staging, "state.json"), raw, 0600); err != nil {
		return err
	}
	generation := filepath.Join(generations, "gen-"+filepath.Base(staging)[len(".stage-"):])
	if err = os.Rename(staging, generation); err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(generation)
		}
	}()
	target := filepath.Join("generations", filepath.Base(generation), "tree")
	link := filepath.Join(root, ".next-"+filepath.Base(generation))
	defer os.Remove(link)
	if err = os.Symlink(target, link); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Rename(link, filepath.Join(root, "active")); err != nil {
		return err
	}
	published = true
	// The new tree is served from here on, so a cleanup failure is a
	// maintenance problem for the log, not a failed deployment.
	if err := collect(generations, filepath.Base(generation), filepath.Base(filepath.Dir(previous))); err != nil {
		a.opts.Logger.Warn("static: old generations not removed", "env", env, "resource", u.Resource.Key, "error", err)
	}
	return nil
}

// collect is collectGenerations; a test replaces it.
var collect = collectGenerations
