//go:build windows

package adapters

import (
	"context"
	"errors"
	"os/exec"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Setpgid is a no-op on Windows: process-tree lifetime is enforced via a
// Windows Job Object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE in
// runManagedProcess.
func Setpgid(*exec.Cmd) {}

func setpgid(cmd *exec.Cmd) {
	Setpgid(cmd)
}

// createKillOnCloseJob creates an anonymous Windows Job Object configured to
// terminate every assigned process and descendant when the job handle closes.
func createKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// runManagedProcess executes cmd inside a Job Object on Windows so context
// cancellation, timeouts, and ErrWaitDelay terminate the entire process tree
// via the kernel job handle without calling taskkill on a reaped/recycled PID.
func runManagedProcess(_ context.Context, cmd *exec.Cmd) error {
	job, _ := createKillOnCloseJob()
	var jobAssigned atomic.Bool
	if job != 0 {
		defer func() { _ = windows.CloseHandle(job) }()
	}

	cmd.Cancel = func() error {
		if job != 0 && jobAssigned.Load() {
			_ = windows.TerminateJobObject(job, 1)
		}
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}

	if err := cmd.Start(); err != nil {
		return err
	}
	if job != 0 && cmd.Process != nil {
		if h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
			if err := windows.AssignProcessToJobObject(job, h); err == nil {
				jobAssigned.Store(true)
			}
			_ = windows.CloseHandle(h)
		}
	}

	err := cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) && job != 0 && jobAssigned.Load() {
		_ = windows.TerminateJobObject(job, 1)
	}
	return err
}
