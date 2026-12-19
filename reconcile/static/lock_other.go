//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package static

import (
	"context"
	"errors"
)

// lockFile refuses on hosts without flock. Other commands can still build.
func lockFile(context.Context, string) (func(), error) {
	return nil, errors.New("static sites need a Unix host for file locking")
}
