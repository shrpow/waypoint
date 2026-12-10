//go:build !unix

package verifier

import (
	"os"
	"os/exec"
)

// startNewProcessGroup has no portable way to group children; the shell itself is killed.
func startNewProcessGroup(cmd *exec.Cmd) {}

// stopProcessGroup falls back to killing the direct child.
func stopProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proc.Kill()
}
