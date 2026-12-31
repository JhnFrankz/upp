package adapters

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestPrepareSudoArgs(t *testing.T) {
	origGOOS := runtimeGOOSFn
	defer func() { runtimeGOOSFn = origGOOS }()
	runtimeGOOSFn = func() string { return "linux" }

	tests := []struct {
		name string
		cmd  string
		args []string
		want []string
	}{
		{
			name: "injects -n after sudo",
			cmd:  "sudo",
			args: []string{"apt", "install", "-y", "gh"},
			want: []string{"-n", "apt", "install", "-y", "gh"},
		},
		{
			name: "does not duplicate -n",
			cmd:  "sudo",
			args: []string{"-n", "pacman", "-S", "go"},
			want: []string{"-n", "pacman", "-S", "go"},
		},
		{
			name: "does not duplicate --non-interactive",
			cmd:  "sudo",
			args: []string{"--non-interactive", "apt", "update"},
			want: []string{"--non-interactive", "apt", "update"},
		},
		{
			name: "leaves non-sudo commands untouched",
			cmd:  "brew",
			args: []string{"upgrade", "gh"},
			want: []string{"upgrade", "gh"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := slices.Clone(tc.args)
			got := PrepareSudoArgsForOS(runtimeGOOSFn(), tc.cmd, in)
			if !slices.Equal(got, tc.want) {
				t.Errorf("PrepareSudoArgsForOS(%q, %q, %v) = %v, want %v", runtimeGOOSFn(), tc.cmd, tc.args, got, tc.want)
			}
		})
	}
}

func TestEnsureSudoAuth(t *testing.T) {
	origGOOS := runtimeGOOSFn
	origTTY := stdinIsTerminalFn
	origAuth := sudoInteractiveAuthFn
	defer func() {
		runtimeGOOSFn = origGOOS
		stdinIsTerminalFn = origTTY
		sudoInteractiveAuthFn = origAuth
	}()

	runtimeGOOSFn = func() string { return "linux" }

	t.Run("TTY runs interactive sudo auth", func(t *testing.T) {
		stdinIsTerminalFn = func() bool { return true }
		called := 0
		sudoInteractiveAuthFn = func(ctx context.Context) error {
			called++
			return nil
		}
		if err := EnsureSudoAuthForOS(context.Background(), runtimeGOOSFn()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if called != 1 {
			t.Errorf("sudoInteractiveAuthFn called %d times, want 1", called)
		}
	})

	t.Run("failed TTY auth returns wrapped error", func(t *testing.T) {
		stdinIsTerminalFn = func() bool { return true }
		authErr := errors.New("exit status 1")
		sudoInteractiveAuthFn = func(ctx context.Context) error {
			return authErr
		}
		err := EnsureSudoAuthForOS(context.Background(), runtimeGOOSFn())
		if !errors.Is(err, authErr) {
			t.Fatalf("err = %v, want errors.Is(authErr)", err)
		}
	})

	t.Run("non-TTY skips interactive sudo auth", func(t *testing.T) {
		stdinIsTerminalFn = func() bool { return false }
		called := 0
		sudoInteractiveAuthFn = func(ctx context.Context) error {
			called++
			return errors.New("should not be called")
		}
		if err := EnsureSudoAuthForOS(context.Background(), runtimeGOOSFn()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if called != 0 {
			t.Errorf("sudoInteractiveAuthFn called %d times, want 0", called)
		}
	})
}

func TestCommandUsesSudo(t *testing.T) {
	tests := []struct {
		cmd  string
		want bool
	}{
		{"sudo apt install -y gh", true},
		{"  sudo -n pacman -S go", true},
		{"echo ok && sudo mv /tmp/go /usr/local/go", true},
		{"pseudocode --check", false},
		{"brew upgrade gh", false},
	}
	for _, tc := range tests {
		if got := CommandUsesSudo(tc.cmd); got != tc.want {
			t.Errorf("CommandUsesSudo(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestEnsureSudoAuthForOS_SkipsNonInteractiveCI(t *testing.T) {
	restore := SetSudoTestSeams(func() bool { return true }, func(context.Context) error {
		return errors.New("sudo -v must not be invoked in non-interactive/CI mode")
	})
	defer restore()

	ctx := WithNonInteractive(context.Background())
	if err := EnsureSudoAuthForOS(ctx, "linux"); err != nil {
		t.Fatalf("EnsureSudoAuthForOS(non-interactive) error = %v, want nil", err)
	}
}

func TestPrepareSudoArgsForOSCtx_TimestampTimeoutZero(t *testing.T) {
	restore := SetSudoTestSeams(func() bool { return true }, func(context.Context) error { return nil })
	defer restore()

	origCached := sudoCachedCheckFn
	defer func() { sudoCachedCheckFn = origCached }()
	sudoCachedCheckFn = func(context.Context) error { return errors.New("a password is required") }

	if err := EnsureSudoAuthForOS(context.Background(), "linux"); err != nil {
		t.Fatalf("EnsureSudoAuthForOS() error = %v", err)
	}

	gotTTY := PrepareSudoArgsForOSCtx(context.Background(), "linux", "sudo", []string{"apt", "update"})
	if slices.Contains(gotTTY, "-n") {
		t.Errorf("interactive TTY with timestamp_timeout=0: got %v, want -n omitted", gotTTY)
	}

	gotCI := PrepareSudoArgsForOSCtx(WithNonInteractive(context.Background()), "linux", "sudo", []string{"apt", "update"})
	if !slices.Equal(gotCI, []string{"-n", "apt", "update"}) {
		t.Errorf("non-interactive/CI with timestamp_timeout=0: got %v, want [-n apt update]", gotCI)
	}
	if !NeedsInteractiveSudoTTY(context.Background(), "linux", "sudo") {
		t.Errorf("NeedsInteractiveSudoTTY(interactive TTY, timestamp_timeout=0) = false, want true")
	}
	if NeedsInteractiveSudoTTY(WithNonInteractive(context.Background()), "linux", "sudo") {
		t.Errorf("NeedsInteractiveSudoTTY(non-interactive/CI) = true, want false")
	}
	if NeedsInteractiveSudoTTY(context.Background(), "windows", "sudo") {
		t.Errorf("NeedsInteractiveSudoTTY(windows) = true, want false")
	}
	if NeedsInteractiveSudoTTY(context.Background(), "linux", "apt") {
		t.Errorf("NeedsInteractiveSudoTTY(non-sudo) = true, want false")
	}

	// ExecArgsInteractiveTTYForOS must execute cleanly in the foreground pgrp
	// and honor already-canceled contexts without spawning.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := ExecArgsInteractiveTTYForOS(canceled, "linux", 0, "go", "version"); !errors.Is(err, context.Canceled) {
		t.Errorf("ExecArgsInteractiveTTYForOS(canceled) err = %v, want context.Canceled", err)
	}
	stdout, _, err := ExecArgsInteractiveTTYForOS(context.Background(), "linux", 5_000_000_000, "go", "version")
	if err != nil {
		t.Fatalf("ExecArgsInteractiveTTYForOS(go version) error = %v", err)
	}
	if stdout == "" {
		t.Errorf("ExecArgsInteractiveTTYForOS(go version) returned empty stdout")
	}
}
