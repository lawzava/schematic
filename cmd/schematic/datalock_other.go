//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package main

import "errors"

// lockDataDir refuses on hosts without flock.
func lockDataDir(string) (func(), error) {
	return nil, errors.New("the schematic server and restore need a Unix host for file locking")
}
