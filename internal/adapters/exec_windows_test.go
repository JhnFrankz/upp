//go:build windows

package adapters

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

func TestRunCommandWithTimeout_WindowsJobObject(t *testing.T) {
	t.Run("completes normal command cleanly", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		cmd := exec.CommandContext(ctx, "cmd", "/C", "echo job-ok")
		stdout, _, err := RunCommandWithTimeout(ctx, cmd)
		if err != nil {
			t.Fatalf("RunCommandWithTimeout error: %v", err)
		}
		if stdout == "" {
			t.Fatal("expected non-empty stdout")
		}
	})

	t.Run("terminates timed-out command tree without hanging", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		cmd := exec.CommandContext(ctx, "cmd", "/C", "ping -n 30 127.0.0.1 >nul")
		_, _, err := RunCommandWithTimeout(ctx, cmd)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("timed-out process tree took too long to terminate: %v", elapsed)
		}
	})
}
