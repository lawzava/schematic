package sqlite

// SetSyncDir replaces how CopyEnv syncs the data directory, so a test can
// observe each sync or fail one. The returned function restores the default.
func SetSyncDir(fn func(dir string) error) (restore func()) {
	old := syncDir
	syncDir = func(a *Adapter, sync func() error) error {
		if err := fn(a.dataDir); err != nil {
			return err
		}
		return sync()
	}
	return func() { syncDir = old }
}
