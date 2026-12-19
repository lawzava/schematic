//go:build unix

package code

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
)

// runInGroup runs cmd in its own process group and, when its context ends,
// kills the whole group: go build runs the compiler and the linker as
// children, and killing only go would leave them running.
//
// Cancel signals the group id, which is the pid of the leader. Once Wait has
// reaped the leader that pid can be reused, so Cancel does nothing after
// Wait returned: the exited flag is set under the same mutex Cancel takes,
// right after Wait. The window inside Wait itself, between the kernel
// reaping the leader and Wait returning, remains; a pid reused within those
// microseconds is accepted as a residual risk.
func runInGroup(cmd *exec.Cmd) error {
	var mu sync.Mutex
	exited := false
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		if exited {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	mu.Lock()
	exited = true
	mu.Unlock()
	return err
}
