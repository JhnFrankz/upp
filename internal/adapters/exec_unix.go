//go:build !windows

package adapters

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
)

// Setpgid marks cmd to run in its own process group on Unix so a timeout
// can kill shell grandchildren too. Windows uses a Job Object instead; the
// build-tag split keeps syscall.SysProcAttr.Setpgid out of Windows builds.
func Setpgid(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func setpgid(cmd *exec.Cmd) {
	Setpgid(cmd)
}

// killProcessGroup kills the command's whole process group on Unix when the
// command owns its process group (Setpgid == true).
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil && cmd.SysProcAttr != nil && cmd.SysProcAttr.Setpgid {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

func runManagedProcess(_ context.Context, cmd *exec.Cmd) error {
	cmd.Cancel = func() error {
		killProcessGroup(cmd)
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		killProcessGroup(cmd)
	}
	return err
}
