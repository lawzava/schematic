//go:build !unix

package code

import "os/exec"

// runInGroup has no process groups to use here; exec.CommandContext kills the
// go process only.
func runInGroup(cmd *exec.Cmd) error { return cmd.Run() }
