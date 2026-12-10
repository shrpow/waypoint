//go:build unix

package verifier

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// startNewProcessGroup makes the child a group leader so its whole tree can be stopped.
func startNewProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// stopProcessGroup kills every process of the invariant, including toolchain children.
func stopProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	if err := syscall.Kill(-proc.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
