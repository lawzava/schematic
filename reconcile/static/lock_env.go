package static

import (
	"context"
	"os"
	"path/filepath"
)

func (a *Adapter) lockEnvironment(ctx context.Context, env string) (func(), error) {
	if err := validEnv(env); err != nil {
		return nil, err
	}
	dir := filepath.Join(a.opts.RootDir, env)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return lockFile(ctx, filepath.Join(dir, ".lock"))
}
