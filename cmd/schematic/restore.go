package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

const restoreUsage = `usage: schematic restore -from <snapshot directory or commit> [flags]

Replace the model with the text snapshot of one generation, for disaster
recovery (decision #22). The whole snapshot is checked first: any edited,
missing or extra file is refused. The model is replaced by difference as one
change by the system actor; nodes that survive keep their notes, and app data
and ink are not touched. Restore refuses while a server uses the data
directory; the draft applies the restored model on the server's next start,
and prod changes only when it is promoted.

  schematic restore -from ./history                 the history worktree, or a copy
  schematic restore -from 3f2a9c1                   a commit of the history
  schematic restore -from 3f2a9c1 -history DIR      a commit of another history

flags:
`

// runRestore implements `schematic restore`.
func runRestore(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	def := func(key, fallback string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return fallback
	}
	var from, data, hist string
	fs := flag.NewFlagSet("schematic restore", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&from, "from", "", "a snapshot directory (holding .schematic), or a commit of the history")
	fs.StringVar(&data, "data", def("SCHEMATIC_DATA", "./data"), "data directory whose model is replaced (env SCHEMATIC_DATA)")
	fs.StringVar(&hist, "history", def("SCHEMATIC_HISTORY", ""), "history repository that -from names a commit of (env SCHEMATIC_HISTORY); default: <data>/history")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n\n%s%s", err, restoreUsage, usage(fs))
	}
	if from == "" || fs.NArg() > 0 {
		return fmt.Errorf("restore needs -from <snapshot directory or commit>\n\n%s%s", restoreUsage, usage(fs))
	}
	if hist == "" {
		hist = filepath.Join(data, historyDir)
	}
	// Read and check the whole snapshot before the store is opened.
	var tree snapshot.Tree
	if st, err := os.Stat(from); err == nil && st.IsDir() {
		if tree, err = snapshot.ReadDir(from); err != nil {
			return err
		}
	} else {
		if _, err := os.Stat(filepath.Join(hist, ".git")); err != nil {
			return fmt.Errorf("%s is not a directory, and %s holds no history to find it in", from, hist)
		}
		if tree, err = snapshot.ReadCommit(hist, from); err != nil {
			return err
		}
	}
	if _, err := snapshot.Parse(tree); err != nil {
		return err
	}
	// A running server holds the lock: restoring under it would change the
	// model behind its back.
	unlock, err := lockDataDir(data)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := model.Open(filepath.Join(data, modelFile), model.WithValidator(kinds.NewValidator(kinds.New())))
	if err != nil {
		return err
	}
	defer store.Close()
	projects, err := listProjects(ctx, store)
	if err != nil {
		return err
	}
	res, err := snapshot.Restore(ctx, store, projects[0].ID, tree)
	if err != nil {
		return err
	}
	if res.ChangeID == "" {
		fmt.Fprintln(stdout, "Nothing to restore: the snapshot and the model are both empty.")
		return nil
	}
	fmt.Fprintf(stdout, "Restored %s generation %d (semantic hash %s) as revision %d of %s.\n",
		res.Generation.Env, res.Generation.Seq, res.Hash, res.Revision, projects[0].Name)
	return nil
}
