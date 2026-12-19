package output

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/term"
)

// TestSelector_KeyHandling is the behavioral contract for the checkbox
// selector (spec ux-patterns "Interactive Update Tool Selection"): all
// pending tools pre-checked, ↑/↓ move, Space toggles, a/n select all/none,
// Enter (\r or \n) confirms, Esc/q cancel, unknown keys ignored, and the
// returned selection preserves display order regardless of interaction order.
func TestSelector_KeyHandling(t *testing.T) {
	opts := []SelectOption{
		{ID: "brew", Label: "brew", Version: "4.0.0 → 4.1.0"},
		{ID: "npm", Label: "npm", Version: "10.0.0 → 10.1.0"},
		{ID: "go", Label: "go", Version: "1.22.0 → 1.23.0"},
		{ID: "docker", Label: "docker", Version: "26.0.0 → 27.0.0"},
	}

	tests := []struct {
		name       string
		input      string
		wantSel    []string
		wantCancel bool
		wantErr    error
	}{
		{
			name:    "enter CR confirms all pre-checked",
			input:   "\r",
			wantSel: []string{"brew", "npm", "go", "docker"},
		},
		{
			name:    "enter LF confirms",
			input:   "\n",
			wantSel: []string{"brew", "npm", "go", "docker"},
		},
		{
			name:    "space toggles the cursor row off",
			input:   " \r",
			wantSel: []string{"npm", "go", "docker"},
		},
		{
			name:    "down then space deselects the second row",
			input:   "\x1b[B \r",
			wantSel: []string{"brew", "go", "docker"},
		},
		{
			name:    "j moves down and space deselects the second row",
			input:   "j \r",
			wantSel: []string{"brew", "go", "docker"},
		},
		{
			name:    "j then k returns to first row",
			input:   "jk \r",
			wantSel: []string{"npm", "go", "docker"},
		},
		{
			name:    "k at first row stays at first row",
			input:   "k \r",
			wantSel: []string{"npm", "go", "docker"},
		},
		{
			name:    "j past last row stays at last row",
			input:   "jjjj \r",
			wantSel: []string{"brew", "npm", "go"},
		},
		{
			name:    "application-mode down arrow deselects the second row",
			input:   "\x1bOB \r",
			wantSel: []string{"brew", "go", "docker"},
		},
		{
			name:    "application-mode up arrow returns to first row",
			input:   "\x1bOB\x1bOA \r",
			wantSel: []string{"npm", "go", "docker"},
		},
		{
			name:    "up from the first row stays and toggles it",
			input:   "\x1b[A \r",
			wantSel: []string{"npm", "go", "docker"},
		},
		{
			name:    "down past the last row stays and toggles it",
			input:   "\x1b[B\x1b[B\x1b[B\x1b[B \r",
			wantSel: []string{"brew", "npm", "go"},
		},
		{
			name:    "n deselects all",
			input:   "n\r",
			wantSel: []string{},
		},
		{
			name:    "a reselects all after n",
			input:   "na\r",
			wantSel: []string{"brew", "npm", "go", "docker"},
		},
		{
			name:       "esc cancels",
			input:      "\x1b",
			wantCancel: true,
		},
		{
			name:       "q cancels",
			input:      "q",
			wantCancel: true,
		},
		{
			name:       "ctrl+c cancels",
			input:      "\x03",
			wantCancel: true,
			wantErr:    context.Canceled,
		},
		{
			name:       "ctrl+d cancels",
			input:      "\x04",
			wantCancel: true,
		},
		{
			name:       "ctrl+c after interaction cancels",
			input:      "\x1b[B \x03",
			wantCancel: true,
			wantErr:    context.Canceled,
		},
		{
			name:       "ctrl+d after interaction cancels",
			input:      "\x1b[B \x04",
			wantCancel: true,
		},
		{
			name:    "unknown keys are ignored",
			input:   "xyz\r",
			wantSel: []string{"brew", "npm", "go", "docker"},
		},
		{
			// Deselect all rows in order brew→npm→go→docker, then reselect
			// docker BEFORE go. The result must still list [go, docker] in
			// display order — appending by interaction order would yield
			// [docker, go].
			name:    "selection preserves display order",
			input:   "\x1b[B\x1b[B\x1b[B \x1b[A\x1b[A\x1b[A \x1b[B \x1b[B \x1b[B \x1b[A \r",
			wantSel: []string{"go", "docker"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			sel := NewCheckboxSelector(&buf, strings.NewReader(tt.input), opts)
			res, err := sel.RunContext(context.Background())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Run() error = %v, want %v", err, tt.wantErr)
			}
			if res.Canceled != tt.wantCancel {
				t.Errorf("Canceled = %v, want %v", res.Canceled, tt.wantCancel)
			}
			if !slices.Equal(res.Selected, tt.wantSel) {
				t.Errorf("Selected = %v, want %v", res.Selected, tt.wantSel)
			}
			// The selector must actually render the option list — a run that
			// returns without rendering proves nothing.
			out := buf.String()
			if !strings.Contains(out, "brew") {
				t.Errorf("output must render the option list, got:\n%s", out)
			}
		})
	}
}

// TestSelector_RenderShape locks the visible checkbox-list shape: checked
// boxes, the cursor marker, inline versions, and the toggle being re-rendered.
func TestSelector_RenderShape(t *testing.T) {
	var buf bytes.Buffer
	opts := []SelectOption{
		{ID: "brew", Label: "brew", Version: "4.0.0 → 4.1.0"},
		{ID: "npm", Label: "npm"},
	}

	sel := NewCheckboxSelector(&buf, strings.NewReader(" \r"), opts)
	res, err := sel.RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled {
		t.Error("Run must not report canceled on Space + Enter")
	}

	out := buf.String()
	if !strings.Contains(out, "[x] brew") {
		t.Errorf("first render must show brew checked, got:\n%s", out)
	}
	if !strings.Contains(out, "[ ] brew") {
		t.Errorf("after Space the toggled row must render unchecked, got:\n%s", out)
	}
	if !strings.Contains(out, "4.0.0 → 4.1.0") {
		t.Errorf("version must render inline, got:\n%s", out)
	}
	if !strings.Contains(out, "▶") {
		t.Errorf("cursor marker must render, got:\n%s", out)
	}
}

// TestSelector_RenderGroupHeader locks the grouped selector contract (task
// 3.3): a SelectOption carrying a non-empty Group renders that group header
// line once, before its options; options with no Group (or the same Group)
// render without repeating the header; and selection still returns the IDs in
// display order.
func TestSelector_RenderGroupHeader(t *testing.T) {
	var buf bytes.Buffer
	opts := []SelectOption{
		{ID: "brew", Label: "brew", Version: "4.0.0 → 4.1.0", Group: "Homebrew"},
		{ID: "gh", Label: "GitHub CLI", Version: "2.3.0 → 2.4.0", Group: "Homebrew"},
		{ID: "npm", Label: "npm"},
	}

	sel := NewCheckboxSelector(&buf, strings.NewReader("\r"), opts)
	res, err := sel.RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled {
		t.Error("Run must not report canceled on Enter")
	}
	if !slices.Equal(res.Selected, []string{"brew", "gh", "npm"}) {
		t.Errorf("Selected = %v, want [brew gh npm]", res.Selected)
	}

	out := buf.String()
	// Group header renders exactly once, before its two options.
	if n := strings.Count(out, "Homebrew"); n != 1 {
		t.Errorf("group header 'Homebrew' must render once, got %d\n%s", n, out)
	}
	// Options present; npm (no Group) renders without a header.
	if !strings.Contains(out, "[x] brew") || !strings.Contains(out, "[x] GitHub CLI") || !strings.Contains(out, "[x] npm") {
		t.Errorf("grouped selector must render all options, got:\n%s", out)
	}
	// Group header precedes its options.
	if strings.Index(out, "Homebrew") > strings.Index(out, "[x] brew") {
		t.Errorf("group header must render before its options, got:\n%s", out)
	}
}

// TestSelector_GroupSelectionPreservesOrder pins the display-order selection
// contract with groups (task 3.3): toggling an option across two groups still
// returns selected IDs in display order (brew group then standalone), never
// interaction order.
func TestSelector_GroupSelectionPreservesOrder(t *testing.T) {
	var buf bytes.Buffer
	opts := []SelectOption{
		{ID: "brew", Label: "brew", Group: "Homebrew"},
		{ID: "gh", Label: "GitHub CLI", Group: "Homebrew"},
		{ID: "npm", Label: "npm"},
	}
	// Deselect brew (cursor stays on brew, one Space): result must be the
	// display-order remaining set [gh, npm] (brew group item then standalone).
	sel := NewCheckboxSelector(&buf, strings.NewReader(" \r"), opts)
	res, err := sel.RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled {
		t.Error("Run must not report canceled")
	}
	if !slices.Equal(res.Selected, []string{"gh", "npm"}) {
		t.Errorf("Selected = %v, want [gh npm]", res.Selected)
	}
}

// --- Raw mode (threat matrix: terminal raw mode) ---
//
// The reader is a real *os.File (os.Pipe read end) so Run enters the raw-mode
// path; makeRawFn/restoreTerm are swapped for recording fakes so the terminal
// is never actually touched.

func TestSelector_RawMode_MakeRawOnceAndRestoreOnConfirm(t *testing.T) {
	var buf bytes.Buffer
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	defer func() { _ = r.Close() }()
	_, _ = w.WriteString("\r")
	_ = w.Close()

	var rawCalls, restoreCalls int
	var rawFD, restoreFD uintptr
	oldMakeRaw, oldRestore := makeRawFn, restoreTerm
	makeRawFn = func(fd int) (*term.State, error) {
		rawCalls++
		rawFD = uintptr(fd)
		return &term.State{}, nil
	}
	restoreTerm = func(fd int, _ *term.State) error {
		restoreCalls++
		restoreFD = uintptr(fd)
		return nil
	}
	defer func() { makeRawFn, restoreTerm = oldMakeRaw, oldRestore }()

	sel := NewCheckboxSelector(&buf, r, []SelectOption{{ID: "brew", Label: "brew"}})
	res, err := sel.RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if rawCalls != 1 {
		t.Errorf("MakeRaw must be called exactly once, got %d calls", rawCalls)
	}
	if restoreCalls != 1 {
		t.Errorf("Restore must be called on confirm, got %d calls", restoreCalls)
	}
	if rawFD != r.Fd() || restoreFD != r.Fd() {
		t.Errorf("MakeRaw/Restore fd mismatch: raw=%d restore=%d reader=%d", rawFD, restoreFD, r.Fd())
	}
	if res.Canceled || len(res.Selected) != 1 {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestSelector_RawMode_RestoreOnCancel(t *testing.T) {
	for _, tt := range []struct {
		name    string
		input   string
		wantErr error
	}{
		{name: "esc", input: "\x1b"},
		{name: "q", input: "q"},
		{name: "ctrl+c", input: "\x03", wantErr: context.Canceled},
		{name: "ctrl+d", input: "\x04"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe() error: %v", err)
			}
			defer func() { _ = r.Close() }()
			_, _ = w.WriteString(tt.input)
			_ = w.Close()

			var restoreCalls int
			oldMakeRaw, oldRestore := makeRawFn, restoreTerm
			makeRawFn = func(fd int) (*term.State, error) { return &term.State{}, nil }
			restoreTerm = func(fd int, _ *term.State) error { restoreCalls++; return nil }
			defer func() { makeRawFn, restoreTerm = oldMakeRaw, oldRestore }()

			sel := NewCheckboxSelector(&buf, r, []SelectOption{{ID: "brew", Label: "brew"}})
			res, err := sel.RunContext(context.Background())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Run() error = %v, want %v", err, tt.wantErr)
			}
			if !res.Canceled {
				t.Errorf("Run must report canceled for input %q", tt.input)
			}
			if restoreCalls != 1 {
				t.Errorf("Restore must be called on cancel, got %d calls", restoreCalls)
			}
		})
	}
}

// panickingWriter injects a panic DURING Run, after raw mode is entered —
// proving the deferred Restore runs on the panic unwind path (threat matrix:
// terminal left in raw state).
type panickingWriter struct{}

func (panickingWriter) Write([]byte) (int, error) { panic("injected panic") }

func TestSelector_RawMode_RestoreOnPanic(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	defer func() { _ = r.Close() }()
	_, _ = w.WriteString("x") // never read: the writer panics on first render
	_ = w.Close()

	var restoreCalls int
	oldMakeRaw, oldRestore := makeRawFn, restoreTerm
	makeRawFn = func(fd int) (*term.State, error) { return &term.State{}, nil }
	restoreTerm = func(fd int, _ *term.State) error { restoreCalls++; return nil }
	defer func() { makeRawFn, restoreTerm = oldMakeRaw, oldRestore }()

	sel := NewCheckboxSelector(panickingWriter{}, r, []SelectOption{{ID: "brew", Label: "brew"}})

	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Error("Run must propagate the injected panic")
			}
		}()
		_, _ = sel.RunContext(context.Background())
		t.Error("Run must panic when the writer panics")
	}()

	if restoreCalls != 1 {
		t.Errorf("Restore must run on panic, got %d calls", restoreCalls)
	}
}

func TestSelector_NonFileReaderSkipsRaw(t *testing.T) {
	var buf bytes.Buffer
	oldMakeRaw, oldRestore := makeRawFn, restoreTerm
	makeRawFn = func(fd int) (*term.State, error) {
		t.Error("MakeRaw must not be called for a non-File reader")
		return &term.State{}, nil
	}
	restoreTerm = func(fd int, _ *term.State) error {
		t.Error("Restore must not be called for a non-File reader")
		return nil
	}
	defer func() { makeRawFn, restoreTerm = oldMakeRaw, oldRestore }()

	sel := NewCheckboxSelector(&buf, strings.NewReader("\r"), []SelectOption{{ID: "brew", Label: "brew"}})
	res, err := sel.RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled || len(res.Selected) != 1 {
		t.Errorf("unexpected result: %+v", res)
	}
}

// TestSelector_GranularOwnedToolTogglingUnderManagerHeaders proves task 3.1 & 3.2:
// in CheckboxSelector, owned tools grouped under a manager header can be toggled
// individually without affecting sibling items in the same manager group or standalone items.
func TestSelector_GranularOwnedToolTogglingUnderManagerHeaders(t *testing.T) {
	var buf bytes.Buffer
	opts := []SelectOption{
		{ID: "gh", Label: "GitHub CLI", Version: "2.45.0 → 2.46.0", Group: "APT Package Manager"},
		{ID: "docker", Label: "Docker CE", Version: "26.1.4 → 27.0.0", Group: "APT Package Manager"},
		{ID: "npm", Label: "npm", Version: "10.0.0 → 10.1.0"},
	}

	// Down arrow (\x1b[B), Space (deselect docker), Enter (\r)
	sel := NewCheckboxSelector(&buf, strings.NewReader("\x1b[B \r"), opts)
	res, err := sel.RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled {
		t.Fatal("Run must not report canceled")
	}
	wantSelected := []string{"gh", "npm"}
	if !slices.Equal(res.Selected, wantSelected) {
		t.Errorf("Selected = %v, want %v", res.Selected, wantSelected)
	}

	out := buf.String()
	if n := strings.Count(out, "APT Package Manager"); n < 1 {
		t.Errorf("expected manager header in output, got:\n%s", out)
	}
	if !strings.Contains(out, "[x] GitHub CLI") {
		t.Errorf("expected gh to remain checked, got:\n%s", out)
	}
	if !strings.Contains(out, "[ ] Docker CE") {
		t.Errorf("expected docker to be unchecked after space, got:\n%s", out)
	}
	if !strings.Contains(out, "[x] npm") {
		t.Errorf("expected npm to remain checked, got:\n%s", out)
	}
}

func TestSelector_ColorRepositioningAndCursorControl(t *testing.T) {
	var buf bytes.Buffer
	opts := []SelectOption{
		{ID: "gh", Label: "GitHub CLI", Version: "2.45.0 → 2.46.0", Group: "APT Package Manager"},
		{ID: "docker", Label: "Docker CE", Version: "26.1.4 → 27.0.0", Group: "APT Package Manager"},
		{ID: "npm", Label: "npm", Version: "10.0.0 → 10.1.0"},
	}

	// Down arrow (\x1b[B), Space (deselect docker), Enter (\r)
	// Total lines = 1 header ("APT Package Manager") + 3 options + 1 footer = 5 lines.
	colorTrue := true
	sel := NewCheckboxSelector(&buf, strings.NewReader("\x1b[B \r"), opts)
	sel.color = &colorTrue
	res, err := sel.RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled {
		t.Fatal("Run must not report canceled")
	}

	out := buf.String()
	// Must hide cursor on start and restore cursor on exit.
	if !strings.Contains(out, "\x1b[?25l") {
		t.Errorf("expected cursor hide sequence \\x1b[?25l in output, got:\n%q", out)
	}
	if !strings.Contains(out, "\x1b[?25h") {
		t.Errorf("expected cursor restore sequence \\x1b[?25h in output, got:\n%q", out)
	}

	// Must reposition cursor up by 5 lines on redraw (\x1b[5A).
	if !strings.Contains(out, "\x1b[5A") {
		t.Errorf("expected cursor up repositioning \\x1b[5A in output, got:\n%q", out)
	}
	// Must render the dim keybinding hint footer.
	if !strings.Contains(out, "\x1b[2mSpace toggle · a all · n none · Enter confirm · q/Esc cancel\x1b[0m") {
		t.Errorf("expected dim keybinding hint footer in output, got:\n%q", out)
	}
	// Must clear line with \r\x1b[K.
	if !strings.Contains(out, "\r\x1b[K") {
		t.Errorf("expected line clear sequence \\r\\x1b[K in output, got:\n%q", out)
	}
}

func TestSelector_BareEsc_NonBlocking(t *testing.T) {
	opts := []SelectOption{
		{ID: "tool1", Label: "tool1"},
	}

	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()

	go func() {
		// Write ONLY bare \x1b without closing the pipe.
		// If Peek(1) blocks waiting for more input, Run will hang.
		_, _ = pw.Write([]byte{0x1b})
		defer func() { _ = pw.Close() }()
	}()

	var buf bytes.Buffer
	sel := NewCheckboxSelector(&buf, pr, opts)

	done := make(chan SelectResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := sel.RunContext(context.Background())
		if err != nil {
			errCh <- err
			return
		}
		done <- res
	}()

	select {
	case res := <-done:
		if !res.Canceled {
			t.Errorf("expected Canceled=true, got %+v", res)
		}
	case err := <-errCh:
		t.Fatalf("unexpected error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("selector blocked indefinitely waiting on bare Esc key")
	}
}

// errAfterReader yields data and then fails with err instead of io.EOF.
type errAfterReader struct {
	data []byte
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestSelector_ReadFailureFailsClosed locks the fail-closed contract: when
// input ends or breaks before an explicit Enter, nothing is confirmed.
func TestSelector_ReadFailureFailsClosed(t *testing.T) {
	opts := []SelectOption{{ID: "brew", Label: "brew"}, {ID: "npm", Label: "npm"}}
	readErr := errors.New("broken pipe")

	tests := []struct {
		name    string
		r       io.Reader
		wantErr error
	}{
		{name: "EOF before Enter cancels", r: strings.NewReader(" "), wantErr: nil},
		{name: "empty input cancels", r: strings.NewReader(""), wantErr: nil},
		{name: "read error cancels and is reported", r: &errAfterReader{data: []byte(" "), err: readErr}, wantErr: readErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			res, err := NewCheckboxSelector(&buf, tt.r, opts).RunContext(context.Background())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if !res.Canceled {
				t.Errorf("Canceled = false, want true")
			}
			if len(res.Selected) != 0 {
				t.Errorf("Selected = %v, want none", res.Selected)
			}
		})
	}
}

// TestSelector_ContextCancelRestoresCursor verifies that canceling the
// context unblocks a pending read, cancels the selection and restores the
// cursor even though the input never produces another byte.
func TestSelector_ContextCancelRestoresCursor(t *testing.T) {
	opts := []SelectOption{{ID: "brew", Label: "brew"}}
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close(); _ = pr.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	var buf bytes.Buffer
	colorTrue := true
	sel := NewCheckboxSelector(&buf, pr, opts)
	sel.color = &colorTrue

	type out struct {
		res SelectResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := sel.RunContext(ctx)
		done <- out{res, err}
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case o := <-done:
		if !o.res.Canceled {
			t.Errorf("Canceled = false, want true")
		}
		if !errors.Is(o.err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", o.err)
		}
		if !strings.Contains(buf.String(), "\x1b[?25h") {
			t.Errorf("cursor not restored, output: %q", buf.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunContext did not return after context cancellation")
	}
}

// writeRecorder captures each Write call separately so tests can assert on
// per-frame framing.
type writeRecorder struct{ writes []string }

func (w *writeRecorder) Write(p []byte) (int, error) {
	w.writes = append(w.writes, string(p))
	return len(p), nil
}

// TestInPlaceFramesDisableLineWrap pins that every in-place redraw frame in
// color mode is bracketed by DECAWM off/on, so a row wider than the terminal
// is cut instead of wrapping onto a second physical row and desynchronizing
// the relative cursor math (\x1b[<n>A). Plain mode never emits it.
func TestInPlaceFramesDisableLineWrap(t *testing.T) {
	const off, on = "\x1b[?7l", "\x1b[?7h"
	frameOK := func(t *testing.T, frame string) {
		t.Helper()
		if !strings.HasPrefix(frame, off) || !strings.HasSuffix(frame, on) {
			t.Errorf("frame not bracketed by no-wrap: %q", frame)
		}
	}

	t.Run("board start and rewrite", func(t *testing.T) {
		rec := &writeRecorder{}
		b := NewCheckBoard(rec, true, []string{"a", "b"})
		b.Start()
		b.Complete(0, ToolResult{Name: "a", Status: StatusCurrent})
		if len(rec.writes) != 2 {
			t.Fatalf("writes = %d, want 2: %q", len(rec.writes), rec.writes)
		}
		for _, f := range rec.writes {
			frameOK(t, f)
		}
	})

	t.Run("selector redraw frames", func(t *testing.T) {
		rec := &writeRecorder{}
		opts := []SelectOption{{ID: "a", Label: "a"}, {ID: "b", Label: "b"}}
		colorTrue := true
		sel := NewCheckboxSelector(rec, strings.NewReader(" \r"), opts)
		sel.color = &colorTrue
		_, err := sel.RunContext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		frames := 0
		for _, f := range rec.writes {
			if strings.Contains(f, "▶") {
				frames++
				frameOK(t, f)
			}
		}
		if frames < 2 {
			t.Errorf("expected at least 2 render frames, got %d", frames)
		}
	})

	t.Run("plain mode emits no wrap control", func(t *testing.T) {
		rec := &writeRecorder{}
		b := NewCheckBoard(rec, false, []string{"a"})
		b.Start()
		b.Complete(0, ToolResult{Name: "a", Status: StatusCurrent})
		for _, f := range rec.writes {
			if strings.Contains(f, "\x1b[?7") {
				t.Errorf("plain mode leaked wrap control: %q", f)
			}
		}
	})
}

func TestSelector_EmptyOptionsSpaceDoesNotPanic(t *testing.T) {
	var buf bytes.Buffer
	res, err := NewCheckboxSelector(&buf, strings.NewReader(" \r"), nil).RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled || len(res.Selected) != 0 {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestSelector_RawModeNoColorUsesCRLF(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	defer func() { _ = r.Close() }()
	_, _ = w.WriteString("\r")
	_ = w.Close()

	oldMakeRaw, oldRestore := makeRawFn, restoreTerm
	makeRawFn = func(int) (*term.State, error) { return &term.State{}, nil }
	restoreTerm = func(int, *term.State) error { return nil }
	defer func() { makeRawFn, restoreTerm = oldMakeRaw, oldRestore }()

	var buf bytes.Buffer
	opts := []SelectOption{{ID: "a", Label: "a", Group: "grp"}}
	if _, err := NewCheckboxSelector(&buf, r, opts).RunContext(context.Background()); err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "\r\n") {
		t.Errorf("raw mode without color must emit CRLF, got %q", out)
	}
	// Every newline in raw mode must be preceded by \r (no staircase).
	if strings.ReplaceAll(out, "\r\n", "") != strings.ReplaceAll(strings.ReplaceAll(out, "\r\n", ""), "\n", "") {
		t.Errorf("found bare LF without CR in raw mode output: %q", out)
	}
}

func TestSelector_SplitArrowOverSlowPipe(t *testing.T) {
	opts := []SelectOption{
		{ID: "brew", Label: "brew"},
		{ID: "npm", Label: "npm"},
	}
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()

	go func() {
		defer func() { _ = pw.Close() }()
		// io.Pipe synchronizes writes with reader consumption, so two sequential
		// writes deterministically exercise a split arrow burst without sleeping.
		_, _ = pw.Write([]byte{0x1b})
		_, _ = pw.Write([]byte("[B \r"))
	}()

	var buf bytes.Buffer
	res, err := NewCheckboxSelector(&buf, pr, opts).RunContext(context.Background())
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Canceled {
		t.Fatalf("split arrow sequence canceled selector unexpectedly")
	}
	if !slices.Equal(res.Selected, []string{"brew"}) {
		t.Errorf("Selected = %v, want [brew] (npm deselected)", res.Selected)
	}
}

func TestSelector_ViewportBounding(t *testing.T) {
	manyOpts := []SelectOption{
		{ID: "t1", Label: "tool1"},
		{ID: "t2", Label: "tool2"},
		{ID: "t3", Label: "tool3"},
		{ID: "t4", Label: "tool4"},
		{ID: "t5", Label: "tool5"},
		{ID: "t6", Label: "tool6"},
		{ID: "t7", Label: "tool7"},
		{ID: "t8", Label: "tool8"},
	}
	groupedOpts := []SelectOption{
		{ID: "g1", Label: "g1", Group: "GroupA"},
		{ID: "g2", Label: "g2", Group: "GroupA"},
		{ID: "g3", Label: "g3", Group: "GroupB"},
		{ID: "g4", Label: "g4", Group: "GroupB"},
		{ID: "g5", Label: "g5", Group: "GroupC"},
		{ID: "g6", Label: "g6", Group: "GroupC"},
	}

	tests := []struct {
		name         string
		opts         []SelectOption
		termHeight   int
		termErr      error
		input        string
		wantSelected []string
		wantContains []string
		wantNotCont  []string
		maxCursorUp  int
	}{
		{
			name:         "initial render bounds height and shows down indicator",
			opts:         manyOpts,
			termHeight:   6, // maxLines=5, bodyBudget=4 -> 3 opts + ↓ + footer = 5 lines
			input:        " \r",
			wantSelected: []string{"t2", "t3", "t4", "t5", "t6", "t7", "t8"},
			wantContains: []string{"↓", "more", "\x1b[5A", "Space toggle · a all · n none · Enter confirm · q/Esc cancel"},
			wantNotCont:  []string{"\x1b[6A", "\x1b[7A", "\x1b[8A", "\x1b[9A"},
			maxCursorUp:  5,
		},
		{
			name:         "scrolling down keeps cursor in view and shows up indicator",
			opts:         manyOpts,
			termHeight:   6,
			input:        "jjjj \r", // move to index 4 (tool5), toggle off
			wantSelected: []string{"t1", "t2", "t3", "t4", "t6", "t7", "t8"},
			wantContains: []string{"↑", "↓", "\x1b[5A"},
			wantNotCont:  []string{"\x1b[6A"},
			maxCursorUp:  5,
		},
		{
			name:         "scrolling to bottom omits down indicator",
			opts:         manyOpts,
			termHeight:   6,
			input:        "jjjjjjj \r", // move to index 7 (tool8), toggle off
			wantSelected: []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"},
			wantContains: []string{"↑", "tool8", "\x1b[5A"},
			wantNotCont:  []string{"\x1b[6A"},
			maxCursorUp:  5,
		},
		{
			name:         "grouped options respect viewport budget",
			opts:         groupedOpts,
			termHeight:   6, // maxLines=5, bodyBudget=4
			input:        "jjjjj \r",
			wantSelected: []string{"g1", "g2", "g3", "g4", "g5"},
			wantContains: []string{"↑", "GroupC", "g6"},
			wantNotCont:  []string{"\x1b[6A", "\x1b[7A"},
			maxCursorUp:  5,
		},
		{
			name:         "termGetSize error falls back to unbounded",
			opts:         manyOpts,
			termHeight:   0,
			termErr:      errors.New("not a tty"),
			input:        " \r",
			wantSelected: []string{"t2", "t3", "t4", "t5", "t6", "t7", "t8"},
			wantContains: []string{"\x1b[9A"}, // 8 opts + 1 footer = 9 lines
			wantNotCont:  []string{"↑", "↓"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr, pw, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe() error: %v", err)
			}

			oldGetSize := termGetSizeFn
			termGetSizeFn = func(int) (int, int, error) {
				return 80, tt.termHeight, tt.termErr
			}
			defer func() { termGetSizeFn = oldGetSize }()

			var outBuf bytes.Buffer
			readDone := make(chan struct{})
			go func() {
				_, _ = io.Copy(&outBuf, pr)
				close(readDone)
			}()

			colorTrue := true
			sel := NewCheckboxSelector(pw, strings.NewReader(tt.input), tt.opts)
			sel.color = &colorTrue
			res, runErr := sel.RunContext(context.Background())
			_ = pw.Close()
			<-readDone
			_ = pr.Close()

			if runErr != nil {
				t.Fatalf("Run() error: %v", runErr)
			}
			if res.Canceled {
				t.Fatalf("Run() canceled unexpectedly")
			}
			if !slices.Equal(res.Selected, tt.wantSelected) {
				t.Errorf("Selected = %v, want %v", res.Selected, tt.wantSelected)
			}

			out := outBuf.String()
			for _, want := range tt.wantContains {
				if !strings.Contains(out, want) {
					t.Errorf("output missing %q, got:\n%q", want, out)
				}
			}
			for _, unwanted := range tt.wantNotCont {
				if strings.Contains(out, unwanted) {
					t.Errorf("output must not contain %q, got:\n%q", unwanted, out)
				}
			}
		})
	}
}

func TestSelector_DoesNotStealSubsequentStdinReads(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	defer func() {
		_ = w.Close()
		_ = r.Close()
	}()

	oldMakeRaw, oldRestore := makeRawFn, restoreTerm
	makeRawFn = func(int) (*term.State, error) { return &term.State{}, nil }
	restoreTerm = func(int, *term.State) error { return nil }
	defer func() { makeRawFn, restoreTerm = oldMakeRaw, oldRestore }()

	if _, err := w.WriteString("\r"); err != nil {
		t.Fatalf("write confirm: %v", err)
	}

	var out bytes.Buffer
	res, err := NewCheckboxSelector(&out, r, []SelectOption{{ID: "brew", Label: "brew"}}).RunContext(context.Background())
	if err != nil {
		t.Fatalf("RunContext() error: %v", err)
	}
	if res.Canceled || !slices.Equal(res.Selected, []string{"brew"}) {
		t.Fatalf("got (selected=%v, canceled=%v), want ([brew], false)", res.Selected, res.Canceled)
	}

	// Write a follow-up confirmation response after RunContext has returned.
	// With an eager bytePump, the orphaned goroutine steals "y\n" and blocks/fails.
	if _, err := w.WriteString("y\n"); err != nil {
		t.Fatalf("write follow-up: %v", err)
	}

	gotCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		var buf [16]byte
		n, readErr := r.Read(buf[:])
		if readErr != nil {
			errCh <- readErr
			return
		}
		gotCh <- string(buf[:n])
	}()

	select {
	case got := <-gotCh:
		if got != "y\n" {
			t.Errorf("follow-up read = %q, want %q", got, "y\n")
		}
	case readErr := <-errCh:
		t.Fatalf("follow-up read error: %v", readErr)
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for follow-up read; selector bytePump stole stdin")
	}
}

func TestSelector_DoesNotOverReadPreBufferedInput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	defer func() { _ = r.Close() }()

	oldMakeRaw, oldRestore := makeRawFn, restoreTerm
	makeRawFn = func(int) (*term.State, error) { return &term.State{}, nil }
	restoreTerm = func(int, *term.State) error { return nil }
	defer func() { makeRawFn, restoreTerm = oldMakeRaw, oldRestore }()

	if _, err := w.WriteString("\ry\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	_ = w.Close()

	var out bytes.Buffer
	res, err := NewCheckboxSelector(&out, r, []SelectOption{{ID: "brew", Label: "brew"}}).RunContext(context.Background())
	if err != nil {
		t.Fatalf("RunContext() error: %v", err)
	}
	if res.Canceled || !slices.Equal(res.Selected, []string{"brew"}) {
		t.Fatalf("got (selected=%v, canceled=%v), want ([brew], false)", res.Selected, res.Canceled)
	}

	rest, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("io.ReadAll() error: %v", err)
	}
	if string(rest) != "y\n" {
		t.Errorf("remaining bytes = %q, want %q", string(rest), "y\n")
	}
}
