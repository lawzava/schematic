package static

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	gitHTTP "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"
)

// Use the go-git protocol directly so transport and redirect policies are per
// adapter. No global transport registry or external git executable is used.
func (a *Adapter) resolveGit(ctx context.Context, s source) (string, string, error) {
	ep, err := transport.NewEndpoint(s.Repo)
	if err != nil {
		return "", "", err
	}
	httpClient, err := a.httpClient()
	if err != nil {
		return "", "", err
	}
	defer httpClient.CloseIdleConnections()
	var client transport.Transport = gitHTTP.NewClient(httpClient)
	if ep.Protocol == "file" && a.allowFile {
		if a.gitTransport == nil {
			return "", "", fmt.Errorf("static: missing test transport")
		}
		client = a.gitTransport
	}
	session, err := client.NewUploadPackSession(ep, nil)
	if err != nil {
		return "", "", err
	}
	defer session.Close()
	refs, err := session.AdvertisedReferencesContext(ctx)
	if err != nil {
		return "", "", err
	}
	var want plumbing.Hash
	if len(s.Ref) == 40 {
		valid := true
		for _, c := range s.Ref {
			if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
				valid = false
				break
			}
		}
		if valid {
			want = plumbing.NewHash(s.Ref)
		}
	}
	if want.IsZero() {
		all, err := refs.AllReferences()
		if err != nil {
			return "", "", err
		}
		names := []plumbing.ReferenceName{plumbing.ReferenceName(s.Ref)}
		if s.Ref != "HEAD" && !strings.HasPrefix(s.Ref, "refs/") {
			names = []plumbing.ReferenceName{plumbing.NewBranchReferenceName(s.Ref), plumbing.NewTagReferenceName(s.Ref)}
		}
		for _, name := range names {
			r, err := storer.ResolveReference(all, name)
			if err == nil {
				want = r.Hash()
				break
			}
		}
		if want.IsZero() {
			return "", "", fmt.Errorf("static: git ref not found")
		}
	}
	req := packp.NewUploadPackRequest()
	req.Wants = []plumbing.Hash{want}
	if refs.Capabilities.Supports(capability.Shallow) {
		req.Depth = packp.DepthCommits(1)
		if err = req.Capabilities.Set(capability.Shallow); err != nil {
			return "", "", err
		}
	} else if !a.allowFile {
		return "", "", fmt.Errorf("static: git server does not support shallow fetch")
	}
	response, err := session.UploadPack(ctx, req)
	if err != nil {
		return "", "", err
	}
	defer response.Close()
	pack, err := os.CreateTemp(filepath.Join(a.opts.RootDir, "cache"), ".gitpack-")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(pack.Name())
	defer pack.Close()
	if _, err = copyLimited(ctx, pack, response, a.opts.MaxArchiveBytes); err != nil {
		return "", "", err
	}
	if _, err = pack.Seek(0, 0); err != nil {
		return "", "", err
	}
	if err = a.checkPack(ctx, pack); err != nil {
		return "", "", err
	}
	if _, err = pack.Seek(0, 0); err != nil {
		return "", "", err
	}
	storage := memory.NewStorage()
	if err = packfile.UpdateObjectStorage(storage, pack); err != nil {
		return "", "", err
	}
	commit, err := object.GetCommit(storage, want)
	// Annotated tags are fetched as objects and peeled without moving the ref.
	for depth := 0; err != nil && depth < 8; depth++ {
		tag, tagErr := object.GetTag(storage, want)
		if tagErr != nil {
			return "", "", err
		}
		want = tag.Target
		commit, err = object.GetCommit(storage, want)
	}
	if err != nil {
		return "", "", err
	}
	tree, err := commit.Tree()
	if err != nil {
		return "", "", err
	}
	if s.Dir != "." {
		tree, err = tree.Tree(s.Dir)
		if err != nil {
			return "", "", err
		}
	}
	archive, err := os.CreateTemp(filepath.Join(a.opts.RootDir, "cache"), ".git-tree-")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	gz := gzip.NewWriter(archive)
	tw := tar.NewWriter(gz)
	var total int64
	count := 0
	var walk func(*object.Tree, string) error
	walk = func(tree *object.Tree, prefix string) error {
		for _, entry := range tree.Entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			count++
			if count > a.opts.MaxFiles {
				return fmt.Errorf("static: git file count limit exceeded")
			}
			if entry.Name == "" || entry.Name == "." || entry.Name == ".." || strings.ContainsAny(entry.Name, "/\\:\x00") {
				return fmt.Errorf("static: unsafe git tree path")
			}
			name := prefix + entry.Name
			switch entry.Mode {
			case filemode.Dir:
				child, err := tree.Tree(entry.Name)
				if err != nil {
					return err
				}
				if err = walk(child, name+"/"); err != nil {
					return err
				}
			case filemode.Regular, filemode.Executable, filemode.Deprecated:
				f, err := tree.TreeEntryFile(&entry)
				if err != nil {
					return err
				}
				if f.Size < 0 || f.Size > a.opts.MaxBytes-total {
					return fmt.Errorf("static: git expanded size limit exceeded")
				}
				if err = tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: f.Size, Typeflag: tar.TypeReg}); err != nil {
					return err
				}
				r, err := f.Reader()
				if err != nil {
					return err
				}
				n, err := copyLimited(ctx, tw, r, a.opts.MaxBytes-total)
				closeErr := r.Close()
				if err != nil {
					return err
				}
				if closeErr != nil {
					return closeErr
				}
				total += n
			default:
				return fmt.Errorf("static: git symlinks and submodules are forbidden")
			}
		}
		return nil
	}
	err = walk(tree, "")
	tarErr := tw.Close()
	gzErr := gz.Close()
	if err != nil {
		return "", "", err
	}
	if tarErr != nil {
		return "", "", tarErr
	}
	if gzErr != nil {
		return "", "", gzErr
	}
	if _, err = archive.Seek(0, 0); err != nil {
		return "", "", err
	}
	digest, err := a.cache(ctx, archive)
	if err != nil {
		return "", "", err
	}
	return commit.Hash.String(), digest, nil
}

// Inspect pack lengths before go-git's in-memory decoder allocates objects.
// The complete fetched repository, including metadata and delta targets, is
// conservatively bounded by MaxBytes, not just the selected output directory.
func (a *Adapter) checkPack(ctx context.Context, f *os.File) error {
	scanner := packfile.NewScanner(f)
	defer scanner.Close()
	_, count, err := scanner.Header()
	if err != nil {
		return err
	}
	if uint64(count) > uint64(a.opts.MaxFiles)*4+100 {
		return fmt.Errorf("static: git object count limit exceeded")
	}
	var total int64
	for i := uint32(0); i < count; i++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		h, err := scanner.NextObjectHeader()
		if err != nil {
			return err
		}
		if h.Length < 0 || h.Length > a.opts.MaxBytes-total {
			return fmt.Errorf("static: git object size limit exceeded")
		}
		total += h.Length
		r, err := scanner.ReadObject()
		if err != nil {
			return err
		}
		if h.Type == plumbing.OFSDeltaObject || h.Type == plumbing.REFDeltaObject {
			br := bufio.NewReader(r)
			_, err = binary.ReadUvarint(br)
			if err != nil {
				r.Close()
				return err
			}
			size, err := binary.ReadUvarint(br)
			if err != nil {
				r.Close()
				return err
			}
			if size > uint64(a.opts.MaxBytes-total) {
				r.Close()
				return fmt.Errorf("static: git delta size limit exceeded")
			}
			total += int64(size)
			_, err = copyLimited(ctx, io.Discard, br, h.Length)
		} else {
			_, err = copyLimited(ctx, io.Discard, r, h.Length)
		}
		closeErr := r.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
