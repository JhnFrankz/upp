package adapters

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

type (
	nonInteractiveCtxKey struct{}
	sudoPreAuthedCtxKey  struct{}
)

// WithNonInteractive returns a derived context that marks execution as
// non-interactive (e.g. --ci mode) so interactive helpers such as sudo -v
// fail fast instead of prompting on a TTY/PTY.
func WithNonInteractive(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, nonInteractiveCtxKey{}, true)
}

// IsNonInteractive reports whether ctx was marked non-interactive via
// WithNonInteractive.
func IsNonInteractive(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(nonInteractiveCtxKey{}).(bool)
	return v
}

// WithSudoPreAuthed returns a derived context marking that EnsureSudoAuthForOS
// has already run for the current phase, preventing duplicate sudo -v prompts
// inside worker goroutines (e.g. over an active CheckBoard).
func WithSudoPreAuthed(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, sudoPreAuthedCtxKey{}, true)
}

// IsSudoPreAuthed reports whether ctx was marked pre-authenticated via
// WithSudoPreAuthed.
func IsSudoPreAuthed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(sudoPreAuthedCtxKey{}).(bool)
	return v
}

const sudoAuthTimeout = 2 * time.Minute

var (
	sudoAuthMu        sync.Mutex
	sudoNoCacheTTY    atomic.Bool
	stdinIsTerminalFn = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd()))
	}
	termGetStateFn    = term.GetState
	termRestoreFn     = term.Restore
	sudoCachedCheckFn = func(ctx context.Context) error {
		return exec.CommandContext(ctx, "sudo", "-n", "true").Run()
	}
	sudoInteractiveAuthFn = func(ctx context.Context) error {
		authCtx, cancel := context.WithTimeout(ctx, sudoAuthTimeout)
		defer cancel()
		cmd := exec.CommandContext(authCtx, "sudo", "-v")
		_, _, err := runForegroundTTYCommand(authCtx, cmd, false)
		return err
	}
)

// SetSudoTestSeams swaps TTY detection and interactive sudo auth for tests and
// returns a restore function.
func SetSudoTestSeams(isTTY func() bool, auth func(context.Context) error) func() {
	origTTY := stdinIsTerminalFn
	origAuth := sudoInteractiveAuthFn
	origCached := sudoCachedCheckFn
	origNoCache := sudoNoCacheTTY.Load()
	sudoNoCacheTTY.Store(false)
	if isTTY != nil {
		stdinIsTerminalFn = isTTY
	}
	if auth != nil {
		sudoInteractiveAuthFn = auth
		sudoCachedCheckFn = func(context.Context) error { return nil }
	}
	return func() {
		stdinIsTerminalFn = origTTY
		sudoInteractiveAuthFn = origAuth
		sudoCachedCheckFn = origCached
		sudoNoCacheTTY.Store(origNoCache)
	}
}

// CommandUsesSudo reports whether a shell command invokes sudo as a word token.
func CommandUsesSudo(command string) bool {
	return hasWord(command, "sudo")
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func hasWord(s, word string) bool {
	if len(word) == 0 || len(s) < len(word) {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(s[offset:], word)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(word)
		leftOK := start == 0 || !isWordByte(s[start-1])
		rightOK := end == len(s) || !isWordByte(s[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
}

// EnsureSudoAuthForOS pre-authenticates sudo credentials on the foreground TTY
// for the specified OS name before spawning a Setpgid background-pgrp child,
// preventing SIGTTIN hangs. It is serialized via sudoAuthMu so concurrent
// check workers never race on /dev/tty, and skipped in non-interactive/CI mode.
func EnsureSudoAuthForOS(ctx context.Context, goos string) error {
	if goos == "windows" || IsNonInteractive(ctx) || !stdinIsTerminalFn() {
		return nil
	}
	sudoAuthMu.Lock()
	defer sudoAuthMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := sudoInteractiveAuthFn(ctx); err != nil {
		return fmt.Errorf("sudo authentication failed: %w", err)
	}
	// On hosts configured with timestamp_timeout=0, `sudo -v` exits 0 without
	// caching credentials, so a subsequent `sudo -n` would always fail. Detect
	// this on interactive TTY runs while keeping --ci/non-TTY fail-closed.
	if err := sudoCachedCheckFn(ctx); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		sudoNoCacheTTY.Store(true)
	} else {
		sudoNoCacheTTY.Store(false)
	}
	return nil
}

// PrepareSudoArgsForOS returns args with "-n" injected right after "sudo" on
// Unix unless non-interactive flags are already present, so background-pgrp
// children fail fast instead of attempting to read from /dev/tty.
func PrepareSudoArgsForOS(goos, name string, args []string) []string {
	if goos == "windows" || name != "sudo" {
		return args
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-n" || a == "--non-interactive" {
			return args
		}
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, "-n")
	out = append(out, args...)
	return slices.Clip(out)
}

// NeedsInteractiveSudoTTY reports whether a sudo invocation on goos must run
// in the foreground TTY process group (omitting -n and Setpgid) because
// timestamp_timeout=0 was detected after `sudo -v` on an interactive TTY.
// Non-interactive (--ci / non-TTY) contexts always return false (fail closed).
func NeedsInteractiveSudoTTY(ctx context.Context, goos, name string) bool {
	return goos != "windows" && name == "sudo" && !IsNonInteractive(ctx) && stdinIsTerminalFn() && sudoNoCacheTTY.Load()
}

// PrepareSudoArgsForOSCtx mirrors PrepareSudoArgsForOS, omitting "-n" only on
// interactive TTY hosts where timestamp_timeout=0 was detected after `sudo -v`.
// Non-interactive (--ci / non-TTY) contexts always keep "-n" (fail closed).
func PrepareSudoArgsForOSCtx(ctx context.Context, goos, name string, args []string) []string {
	if NeedsInteractiveSudoTTY(ctx, goos, name) {
		return args
	}
	return PrepareSudoArgsForOS(goos, name, args)
}
