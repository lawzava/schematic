package snapshot

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Author names the author and committer of every snapshot commit.
const Author = "schematic"

// branch is the branch a new history repository starts on.
const branch = "main"

// Repo is the local history: a normal, non-bare git repository (so `git log`
// and `git diff` work on it) with one commit per generation, written with the
// pure-Go go-git library; no git binary is needed. Its worktree always holds
// the newest snapshot. A Repo is safe for concurrent use; commits are
// serialized.
type Repo struct {
	dir  string
	repo *git.Repository
	mu   sync.Mutex
	// index maps <env>/<seq> to the commits whose trailer names it, newest
	// first, built from the history on the first Find and kept up to date by
	// Commit.
	index map[string][]string
}

// Find returns the commits whose trailer names a generation, newest first. A
// trailer is only a claim: callers check a commit's tree (Verify) before they
// trust it.
func (r *Repo) Find(env string, seq int64) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.index == nil {
		index := map[string][]string{}
		head, err := r.repo.Head()
		if err == nil {
			it, err := r.repo.Log(&git.LogOptions{From: head.Hash()})
			if err != nil {
				return nil, err
			}
			err = it.ForEach(func(c *object.Commit) error {
				if k := generationOf(c.Message); k != "" {
					index[k] = append(index[k], c.Hash.String())
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
			return nil, err
		}
		r.index = index
	}
	return slices.Clone(r.index[generationKey(env, seq)]), nil
}

// Verify reports whether a commit's tree is the whole, unedited snapshot of
// the generation m names: it parses, and its generation.yaml has m's env, seq
// and semantic hash.
func (r *Repo) Verify(commit string, m Meta) bool {
	t, err := r.Read(commit)
	if err != nil {
		return false
	}
	p, err := Parse(t)
	return err == nil && p.Generation.Env == m.Env && p.Generation.Seq == m.Seq && p.Generation.SemanticHash == m.SemanticHash
}

// generationOf reads the generation trailer of a commit message.
func generationOf(msg string) string {
	for _, line := range strings.Split(msg, "\n") {
		if k, ok := strings.CutPrefix(line, trailer+" "); ok {
			return strings.TrimSpace(k)
		}
	}
	return ""
}

// OpenRepo opens the history repository in dir, creating it (mode 0700) when
// there is none.
func OpenRepo(dir string) (*Repo, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("snapshot: history: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("snapshot: history: %w", err)
	}
	r, err := git.PlainOpen(dir)
	if errors.Is(err, git.ErrRepositoryNotExists) {
		r, err = git.PlainInitWithOptions(dir, &git.PlainInitOptions{
			InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName(branch)},
		})
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot: history %s: %w", dir, err)
	}
	repo := &Repo{dir: dir, repo: r}
	// A crash between moving the branch and resetting the worktree in Commit
	// leaves the worktree behind HEAD; put it back.
	if err := repo.sync(); err != nil {
		return nil, err
	}
	return repo, nil
}

// sync makes the index and worktree match HEAD, when there is one.
func (r *Repo) sync() error {
	head, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("snapshot: history head: %w", err)
	}
	wt, err := r.repo.Worktree()
	if err != nil {
		return err
	}
	if err := wt.Reset(&git.ResetOptions{Commit: head.Hash(), Mode: git.HardReset}); err != nil {
		return fmt.Errorf("snapshot: history worktree: %w", err)
	}
	return nil
}

// Dir is the repository's directory.
func (r *Repo) Dir() string { return r.dir }

// Commit records t as the next commit on the current branch, authored by
// schematic at when (the generation's applied time; no wall clock), and makes
// the worktree match it. It returns the commit hash. The tree holds exactly
// the files of t: files of the previous snapshot that t lacks are gone.
func (r *Repo) Commit(t Tree, message string, when time.Time) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tree, err := r.writeTree(t)
	if err != nil {
		return "", err
	}
	var parents []plumbing.Hash
	head, err := r.repo.Head()
	switch {
	case err == nil:
		parents = []plumbing.Hash{head.Hash()}
	case !errors.Is(err, plumbing.ErrReferenceNotFound):
		return "", fmt.Errorf("snapshot: history head: %w", err)
	}
	sig := object.Signature{Name: Author, When: when.UTC()}
	c := &object.Commit{Author: sig, Committer: sig, Message: message, TreeHash: tree, ParentHashes: parents}
	obj := r.repo.Storer.NewEncodedObject()
	if err := c.Encode(obj); err != nil {
		return "", err
	}
	hash, err := r.repo.Storer.SetEncodedObject(obj)
	if err != nil {
		return "", fmt.Errorf("snapshot: history commit: %w", err)
	}
	name := plumbing.NewBranchReferenceName(branch)
	if ref, err := r.repo.Storer.Reference(plumbing.HEAD); err == nil && ref.Type() == plumbing.SymbolicReference {
		name = ref.Target()
	}
	if err := r.repo.Storer.SetReference(plumbing.NewHashReference(name, hash)); err != nil {
		return "", fmt.Errorf("snapshot: history branch: %w", err)
	}
	wt, err := r.repo.Worktree()
	if err != nil {
		return "", err
	}
	if err := wt.Reset(&git.ResetOptions{Commit: hash, Mode: git.HardReset}); err != nil {
		return "", fmt.Errorf("snapshot: history worktree: %w", err)
	}
	if k := generationOf(message); k != "" && r.index != nil {
		r.index[k] = append([]string{hash.String()}, r.index[k]...)
	}
	return hash.String(), nil
}

// dir is one directory of a tree being written.
type dir struct {
	files map[string][]byte
	dirs  map[string]*dir
}

func (r *Repo) writeTree(t Tree) (plumbing.Hash, error) {
	root := &dir{files: map[string][]byte{}, dirs: map[string]*dir{}}
	for p, b := range t {
		parts := strings.Split(p, "/")
		d := root
		for _, part := range parts[:len(parts)-1] {
			if part == "" || part == "." || part == ".." {
				return plumbing.ZeroHash, fmt.Errorf("snapshot: bad path %q", p)
			}
			next, ok := d.dirs[part]
			if !ok {
				next = &dir{files: map[string][]byte{}, dirs: map[string]*dir{}}
				d.dirs[part] = next
			}
			d = next
		}
		d.files[parts[len(parts)-1]] = b
	}
	return r.writeDir(root)
}

func (r *Repo) writeDir(d *dir) (plumbing.Hash, error) {
	var entries []object.TreeEntry
	for name, b := range d.files {
		obj := r.repo.Storer.NewEncodedObject()
		obj.SetType(plumbing.BlobObject)
		obj.SetSize(int64(len(b)))
		w, err := obj.Writer()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if _, err := w.Write(b); err != nil {
			return plumbing.ZeroHash, err
		}
		if err := w.Close(); err != nil {
			return plumbing.ZeroHash, err
		}
		h, err := r.repo.Storer.SetEncodedObject(obj)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		entries = append(entries, object.TreeEntry{Name: name, Mode: filemode.Regular, Hash: h})
	}
	for name, sub := range d.dirs {
		h, err := r.writeDir(sub)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		entries = append(entries, object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: h})
	}
	// Git orders entries by name, a directory as if its name ended in "/".
	key := func(e object.TreeEntry) string {
		if e.Mode == filemode.Dir {
			return e.Name + "/"
		}
		return e.Name
	}
	slices.SortFunc(entries, func(a, b object.TreeEntry) int { return strings.Compare(key(a), key(b)) })
	obj := r.repo.Storer.NewEncodedObject()
	if err := (&object.Tree{Entries: entries}).Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	return r.repo.Storer.SetEncodedObject(obj)
}

// Read returns the snapshot tree of a commit: a full or abbreviated hash, a
// branch, or HEAD.
func (r *Repo) Read(rev string) (Tree, error) { return readCommit(r.repo, r.dir, rev) }

// ReadCommit reads a commit's tree from the history in dir without changing
// the repository.
func ReadCommit(dir, rev string) (Tree, error) {
	r, err := git.PlainOpen(dir)
	if err != nil {
		return nil, fmt.Errorf("snapshot: history %s: %w", dir, err)
	}
	return readCommit(r, dir, rev)
}

func readCommit(repo *git.Repository, dir, rev string) (Tree, error) {
	h, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return nil, fmt.Errorf("snapshot: no commit %q in %s: %w", rev, dir, err)
	}
	c, err := repo.CommitObject(*h)
	if err != nil {
		return nil, fmt.Errorf("snapshot: commit %s: %w", rev, err)
	}
	files, err := c.Files()
	if err != nil {
		return nil, err
	}
	t := Tree{}
	err = files.ForEach(func(f *object.File) error {
		if f.Mode != filemode.Regular {
			return fmt.Errorf("%w: %s is not a regular file", ErrPartialEdit, f.Name)
		}
		rd, err := f.Reader()
		if err != nil {
			return err
		}
		defer rd.Close()
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, rd); err != nil {
			return err
		}
		t[f.Name] = buf.Bytes()
		return nil
	})
	return t, err
}

// LogEntry is one commit of the history.
type LogEntry struct {
	Hash    string
	Author  string
	When    time.Time
	Message string
}

// Log lists the history in dir, newest first.
func Log(dir string) ([]LogEntry, error) {
	r, err := git.PlainOpen(dir)
	if err != nil {
		return nil, err
	}
	it, err := r.Log(&git.LogOptions{})
	if err != nil {
		return nil, err
	}
	var out []LogEntry
	err = it.ForEach(func(c *object.Commit) error {
		out = append(out, LogEntry{Hash: c.Hash.String(), Author: c.Author.Name, When: c.Author.When, Message: c.Message})
		return nil
	})
	return out, err
}

// Clean reports whether the worktree in dir matches its newest commit.
func Clean(dir string) (bool, error) {
	r, err := git.PlainOpen(dir)
	if err != nil {
		return false, err
	}
	wt, err := r.Worktree()
	if err != nil {
		return false, err
	}
	st, err := wt.Status()
	if err != nil {
		return false, err
	}
	return st.IsClean(), nil
}
