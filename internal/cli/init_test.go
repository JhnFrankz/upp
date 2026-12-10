package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/lock"
)

func TestInit_LockAlreadyRunning(t *testing.T) {
	probeHome(t)

	deps := initDeps{
		acquireLock: func() (*lock.Lock, error) {
			return nil, &lock.ErrAlreadyRunning{PID: 1234}
		},
	}

	err := runInit(context.Background(), &GlobalFlags{}, deps)
	if err == nil {
		t.Fatal("expected error when lock is already held, got nil")
	}
	if !strings.Contains(err.Error(), "another instance of upp is currently running") {
		t.Errorf("expected error containing 'another instance of upp is currently running', got: %v", err)
	}
}

func TestInit_LockAcquiredAndReleased(t *testing.T) {
	probeHome(t)

	lockPath, err := lock.DefaultLockPath()
	if err != nil {
		t.Fatalf("DefaultLockPath: %v", err)
	}

	acquireCalled := false
	deps := initDeps{
		acquireLock: func() (*lock.Lock, error) {
			acquireCalled = true
			return lock.Acquire(lockPath)
		},
	}

	err = runInit(context.Background(), &GlobalFlags{CI: true}, deps)
	if err != nil {
		t.Fatalf("runInit unexpected error: %v", err)
	}
	if !acquireCalled {
		t.Fatal("acquireLock was not called")
	}

	// Verify the lock was released by defer — acquiring again should succeed.
	l2, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("lock was not released after runInit returned: %v", err)
	}
	_ = l2.Release()
}

func TestInit_OverwritePrompt_CaseInsensitive(t *testing.T) {
	cases := []struct {
		input       string
		expectAbort bool
	}{
		{"y", false},
		{"yes", false},
		{"Y", false},
		{"YES", false},
		{" Yes ", false},
		{"n", true},
		{"no", true},
		{"", true},
		{"other", true},
	}

	for _, tc := range cases {
		t.Run("input="+tc.input, func(t *testing.T) {
			probeHome(t)
			sentinelConfig := config.DefaultConfig()
			sentinelConfig.Custom = map[string]config.CustomTool{
				"sentinel": {Command: "echo sentinel"},
			}
			if err := config.Save(sentinelConfig); err != nil {
				t.Fatalf("config.Save: %v", err)
			}

			deps := initDeps{
				scanPrompt: func() string {
					return tc.input
				},
			}

			err := runInit(context.Background(), &GlobalFlags{CI: false}, deps)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			loaded, _, err := config.Load()
			if err != nil {
				t.Fatalf("config.Load: %v", err)
			}

			_, hasSentinel := loaded.Custom["sentinel"]
			if tc.expectAbort && !hasSentinel {
				t.Errorf("expected abort with sentinel preserved, but sentinel was overwritten for input %q", tc.input)
			}
			if !tc.expectAbort && hasSentinel {
				t.Errorf("expected overwrite removing sentinel, but sentinel remains for input %q", tc.input)
			}
		})
	}
}

func TestInit_CanceledContext(t *testing.T) {
	probeHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := runInit(ctx, &GlobalFlags{CI: true}, initDeps{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runInit(canceled) error = %v, want context.Canceled", err)
	}
}
