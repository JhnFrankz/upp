package adapters

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// execReapDelay bounds how long Wait waits for the command's output pipes to
// close after the command itself has exited. A descendant holding the pipes
// (e.g. an npm/pnpm worker) must not be able to block the caller forever.
const execReapDelay = 5 * time.Second

// Test seams (D1): package-level function variables swapped by tests via
// setExecFakes so CustomAdapter can be exercised hermetically without
// executing real subprocesses. Production behavior is preserved — the vars
// initialize to real implementations and are only replaced inside tests.
var (
	shellExecWithTimeoutFn = defaultShellExecWithTimeout
	lookPathFn             = exec.LookPath
	runtimeGOOSFn          = func() string { return runtime.GOOS }
)

// defaultShellExecWithTimeout runs a command via the platform shell and kills it —
// including its whole process group on Unix — once timeout expires, so
// pipeline/grandchild work (curl|tar, sudo apt, brew...) cannot outlive the
// deadline. The returned error is errors.Is-detectable as
// context.DeadlineExceeded. On Windows only the direct child is terminated.
// Delegates to the shared ExecShellWithTimeoutForOS implementation.
func defaultShellExecWithTimeout(ctx context.Context, command string, timeout time.Duration) (string, string, error) {
	stdout, stderr, err := ExecShellWithTimeoutForOS(ctx, runtimeGOOSFn(), command, timeout, true)
	return strings.TrimSpace(stdout), strings.TrimSpace(stderr), err
}

// ExecShellWithTimeoutForOS runs a command via the platform shell for goos and
// kills it — including its whole process group on Unix — once timeout expires.
// When checkSudo is true on Unix and command invokes sudo, EnsureSudoAuthForOS
// is called (unless ctx is already marked via WithSudoPreAuthed) before
// spawning. On interactive TTY hosts where timestamp_timeout=0 was detected,
// sudo commands run in the foreground TTY process group so sudo can prompt
// on /dev/tty instead of hanging on SIGTTOU/SIGTTIN.
func ExecShellWithTimeoutForOS(ctx context.Context, goos, command string, timeout time.Duration, checkSudo bool) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if goos != "windows" && checkSudo && CommandUsesSudo(command) {
		if !IsSudoPreAuthed(ctx) {
			if err := EnsureSudoAuthForOS(ctx, goos); err != nil {
				return "", "", err
			}
		}
		if NeedsInteractiveSudoTTY(ctx, goos, "sudo") {
			return ExecShellInteractiveTTYForOS(ctx, goos, command, timeout)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if goos == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
		// Own process group so the timeout can kill shell grandchildren too.
		setpgid(cmd)
	}

	return RunCommandWithTimeout(ctx, cmd)
}

// ExecArgsWithTimeoutForOS runs an explicit command (no shell) for goos and
// kills it — including its whole process group on Unix — once timeout expires.
func ExecArgsWithTimeoutForOS(ctx context.Context, goos string, timeout time.Duration, name string, args ...string) (string, string, error) {
	return ExecArgsWithTimeoutForOSEnv(ctx, goos, timeout, nil, name, args...)
}

// runForegroundTTYCommand runs cmd in the caller's foreground process group
// with os.Stdin attached. It snapshots and restores terminal state on exit,
// and sends os.Interrupt (not SIGKILL) in cmd.Cancel so interactive programs
// such as sudo can restore TTY echo state cleanly before exiting. Callers must
// hold sudoAuthMu.
func runForegroundTTYCommand(ctx context.Context, cmd *exec.Cmd, captureOutput bool) (stdout, stderr string, err error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdin = os.Stdin
	if captureOutput {
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	cmd.WaitDelay = execReapDelay

	if stdinIsTerminalFn() {
		fd := int(os.Stdin.Fd())
		if state, stateErr := termGetStateFn(fd); stateErr == nil {
			defer func() { _ = termRestoreFn(fd, state) }()
		}
	}

	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return cmd.Process.Signal(os.Interrupt)
		}
		return nil
	}

	err = cmd.Run()
	if err != nil && ctx.Err() != nil {
		return stdoutBuf.String(), stderrBuf.String(), fmt.Errorf("%w: %v", ctx.Err(), err)
	}
	return stdoutBuf.String(), stderrBuf.String(), err
}

// ExecArgsInteractiveTTYForOS runs an explicit command (no shell) in the
// foreground process group with os.Stdin attached, serialized via sudoAuthMu.
// Used when sudo must prompt on /dev/tty (e.g. timestamp_timeout=0 hosts) so
// POSIX job control never stops the child with SIGTTOU/SIGTTIN.
func ExecArgsInteractiveTTYForOS(ctx context.Context, goos string, timeout time.Duration, name string, args ...string) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sudoAuthMu.Lock()
	defer sudoAuthMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	return runForegroundTTYCommand(ctx, cmd, true)
}

// ExecShellInteractiveTTYForOS runs a shell command via `sh -c` in the
// foreground process group with os.Stdin attached, serialized via sudoAuthMu.
// Used for custom sudo commands on interactive TTY hosts where
// timestamp_timeout=0 was detected.
func ExecShellInteractiveTTYForOS(ctx context.Context, goos, command string, timeout time.Duration) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sudoAuthMu.Lock()
	defer sudoAuthMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	return runForegroundTTYCommand(ctx, cmd, true)
}

// ExecArgsWithTimeoutForOSEnv runs an explicit command (no shell) with extra
// environment KEY=VALUE entries merged on top of os.Environ().
func ExecArgsWithTimeoutForOSEnv(ctx context.Context, goos string, timeout time.Duration, env []string, name string, args ...string) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = mergeEnv(cmd.Environ(), env)
	}
	if goos != "windows" {
		// Own process group so the timeout can kill descendants too.
		setpgid(cmd)
	}

	return RunCommandWithTimeout(ctx, cmd)
}

func mergeEnv(base, overrides []string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	overrideKeys := make(map[string]struct{}, len(overrides))
	for _, kv := range overrides {
		if k, _, ok := strings.Cut(kv, "="); ok {
			overrideKeys[k] = struct{}{}
		}
	}
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if _, drop := overrideKeys[k]; drop {
				continue
			}
		}
		out = append(out, kv)
	}
	return append(out, overrides...)
}

// RunCommandWithTimeout runs a started command under ctx, killing the whole
// process group (Unix) when the context expires, and returns its stdout,
// stderr and error. It is the single implementation of the exec-timeout
// pattern used by the three seams (custom shellExecWithTimeout, official
// runCmdFn/runCmdArgsFn).
//
// Guarantees:
//   - On timeout the returned error is errors.Is(err, context.DeadlineExceeded)-
//     detectable, deterministically — including when the child exits at the
//     same instant the deadline fires (the pre-shared select raced on the
//     both-ready case).
//   - The process group is killed only while the command may still be alive:
//     in the ctx.Done branch (Wait has not returned) and on ErrWaitDelay
//     (the child closed its pipes but descendants may still run). A completed
//     Wait is never followed by a group kill, so a reaped PID cannot be
//     signaled (no PID-reuse window).
//   - cmd.WaitDelay is set here so a descendant holding the output pipes
//     cannot hang Wait past execReapDelay.
//
// The command must be built with Setpgid on Unix (exec.CommandContext does
// not create a process group by itself) for the group kill to reach
// descendants; callers that skip Setpgid still get a bounded direct-child
// kill via the context.
func RunCommandWithTimeout(ctx context.Context, cmd *exec.Cmd) (stdout, stderr string, err error) {
	var stdoutBuf, stderrBuf bytes.Buffer

	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	cmd.WaitDelay = execReapDelay

	err = runManagedProcess(ctx, cmd)
	if err != nil && ctx.Err() != nil {
		return stdoutBuf.String(), stderrBuf.String(), fmt.Errorf("%w: %v", ctx.Err(), err)
	}
	if err != nil {
		return stdoutBuf.String(), stderrBuf.String(), err
	}
	return stdoutBuf.String(), stderrBuf.String(), nil
}
