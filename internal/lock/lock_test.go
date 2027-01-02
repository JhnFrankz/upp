package lock_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/lock"
)

func TestAcquireAndRelease(t *testing.T) {
	tmpDir := t.TempDir()
	lockPath := filepath.Join(tmpDir, "sub", "test.lock")

	l, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if l == nil {
		t.Fatal("expected non-nil lock")
	}

	// Verify file exists
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock file does not exist: %v", err)
	}

	if err := l.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}

	// Calling release again should be a no-op / nil error
	if err := l.Release(); err != nil {
		t.Fatalf("second Release failed: %v", err)
	}
}

func TestAcquireWhileLocked(t *testing.T) {
	tmpDir := t.TempDir()
	lockPath := filepath.Join(tmpDir, "test.lock")

	l1, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}
	defer func() { _ = l1.Release() }()

	// Try acquiring again with a different call (same process or simulate concurrent instance)
	// In Unix, flock locks per open file description, so opening the same file again and flocking will fail.
	l2, err := lock.Acquire(lockPath)
	if err == nil {
		_ = l2.Release()
		t.Fatal("expected error acquiring already-locked file, got nil")
	}

	var errRunning *lock.ErrAlreadyRunning
	if !errors.As(err, &errRunning) {
		t.Fatalf("expected *lock.ErrAlreadyRunning, got %T: %v", err, err)
	}

	if errRunning.PID != os.Getpid() {
		t.Fatalf("expected PID %d, got %d", os.Getpid(), errRunning.PID)
	}

	if errRunning.Error() == "" {
		t.Fatal("expected non-empty Error() string")
	}
}

func TestReacquireAfterRelease(t *testing.T) {
	tmpDir := t.TempDir()
	lockPath := filepath.Join(tmpDir, "test.lock")

	l1, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}

	if err := l1.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}

	l2, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("second Acquire failed: %v", err)
	}
	defer func() { _ = l2.Release() }()
}

func TestDefaultLockPath(t *testing.T) {
	p, err := lock.DefaultLockPath()
	if err != nil {
		t.Fatalf("DefaultLockPath failed: %v", err)
	}
	if p == "" {
		t.Fatal("expected non-empty default lock path")
	}
	if filepath.Base(p) != "upp.lock" {
		t.Fatalf("expected lock file named upp.lock, got %s", filepath.Base(p))
	}
	expectedDir, err := config.CacheDir()
	if err != nil {
		t.Fatalf("config.CacheDir failed: %v", err)
	}
	expectedPath := filepath.Join(expectedDir, "upp.lock")
	if p != expectedPath {
		t.Errorf("DefaultLockPath() = %q, want %q", p, expectedPath)
	}
}

func TestErrAlreadyRunningMessage(t *testing.T) {
	tests := []struct {
		name     string
		err      *lock.ErrAlreadyRunning
		expected string
	}{
		{
			name:     "with PID",
			err:      &lock.ErrAlreadyRunning{PID: 1234},
			expected: "another instance of upp is currently running (PID: 1234)",
		},
		{
			name:     "without PID",
			err:      &lock.ErrAlreadyRunning{PID: 0},
			expected: "another instance of upp is currently running",
		},
		{
			name:     "negative PID",
			err:      &lock.ErrAlreadyRunning{PID: -1},
			expected: "another instance of upp is currently running",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.expected {
				t.Errorf("expected %q, got %q", tc.expected, got)
			}
		})
	}
}

func TestReleaseDeletesLockFile(t *testing.T) {
	tmpDir := t.TempDir()
	lockPath := filepath.Join(tmpDir, "test.lock")

	l, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected lock file to exist, got: %v", err)
	}

	if err := l.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}

	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("expected lock file to be removed after Release, but stat err was: %v", err)
	}
}

func TestTryLockAndUnlock(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "file.lock")

	f1, err := os.OpenFile(filePath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("failed to open f1: %v", err)
	}
	defer func() { _ = f1.Close() }()

	if err := lock.TryLock(f1); err != nil {
		t.Fatalf("TryLock on f1 failed: %v", err)
	}

	// Second open file descriptor on the same path should fail with ErrLocked
	f2, err := os.OpenFile(filePath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("failed to open f2: %v", err)
	}
	defer func() { _ = f2.Close() }()

	err2 := lock.TryLock(f2)
	if !errors.Is(err2, lock.ErrLocked) {
		t.Fatalf("expected ErrLocked on f2, got: %v", err2)
	}

	// Unlock f1, then f2 should be able to acquire
	if err := lock.Unlock(f1); err != nil {
		t.Fatalf("Unlock f1 failed: %v", err)
	}

	if err := lock.TryLock(f2); err != nil {
		t.Fatalf("TryLock on f2 after f1 unlock failed: %v", err)
	}
	_ = lock.Unlock(f2)
}

func TestLock_ConcurrentRelease(t *testing.T) {
	tmpDir := t.TempDir()
	lockPath := filepath.Join(tmpDir, "concurrent.lock")

	l, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	const goroutines = 10
	var wg sync.WaitGroup
	errs := make([]error, goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = l.Release()
		}(i)
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d Release() returned error: %v", i, err)
		}
	}

	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("expected lock file removed, got err: %v", err)
	}
}

func TestLock_CrossProcessHelper(t *testing.T) {
	lockPath := os.Getenv("UPP_TEST_LOCK_HELPER_PATH")
	if lockPath == "" {
		return
	}
	l, err := lock.Acquire(lockPath)
	if err == nil {
		_ = l.Release()
		os.Exit(0)
	}
	var errRunning *lock.ErrAlreadyRunning
	if errors.As(err, &errRunning) {
		os.Exit(42)
	}
	t.Fatalf("unexpected lock error in helper: %v", err)
}

func TestAcquire_CrossProcess(t *testing.T) {
	tmpDir := t.TempDir()
	lockPath := filepath.Join(tmpDir, "cross.lock")

	l, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	defer func() { _ = l.Release() }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestLock_CrossProcessHelper$")
	cmd.Env = append(os.Environ(), "UPP_TEST_LOCK_HELPER_PATH="+lockPath)
	err = cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("child Acquire while parent holds lock: err=%v, want exit code 42", err)
	}
}

func TestRelease_DoesNotUnlinkRecreatedLockfile(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("Unix unlink-and-recreate inode identity test")
	}
	tmpDir := t.TempDir()
	lockPath := filepath.Join(tmpDir, "recreated.lock")

	l1, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}

	// Simulate external removal and recreation by a second holder.
	if err := os.Remove(lockPath); err != nil {
		t.Fatalf("external Remove failed: %v", err)
	}
	l2, err := lock.Acquire(lockPath)
	if err != nil {
		t.Fatalf("second Acquire failed: %v", err)
	}
	defer func() { _ = l2.Release() }()

	if err := l1.Release(); err != nil {
		t.Fatalf("first Release failed: %v", err)
	}

	// l2's recreated lockfile must still exist at lockPath.
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("l1.Release() unlinked l2's recreated lockfile: %v", err)
	}
}
