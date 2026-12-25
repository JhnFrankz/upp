//go:build windows

package official

import (
	"context"
	"os/exec"
	"testing"
)

func TestIsWingetNoUpdateErr_WindowsExitCode(t *testing.T) {
	// WinGet UPDATE_NOT_APPLICABLE: 0x8A15002B (-1978335189).
	err := exec.Command("cmd", "/c", "exit /b -1978335189").Run()
	if err == nil {
		t.Fatal("expected non-nil error for exit code -1978335189")
	}
	if !isWingetNoUpdateErr(err) {
		t.Fatalf("isWingetNoUpdateErr(%v) = false, want true", err)
	}

	otherErr := exec.Command("cmd", "/c", "exit /b 1").Run()
	if isWingetNoUpdateErr(otherErr) {
		t.Fatalf("isWingetNoUpdateErr(exit 1) = true, want false")
	}

	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"winget": true},
		cmdArgs: map[string]fakeResult{
			"winget --version": {stdout: "v1.8.2301"},
			"winget list --id gh --exact --accept-source-agreements --disable-interactivity": {stdout: "Name  Id  Version  Source\n------\ngithub-cli  gh  2.45.0  winget\n"},
		},
		shell: map[string]fakeResult{
			wingetSelfUpdateCmd: {err: err},
			"winget upgrade --id gh --exact --accept-source-agreements --accept-package-agreements --disable-interactivity": {err: err},
		},
	})

	w := &WingetAdapter{}
	res, callErr := w.Update(context.Background(), false)
	if callErr != nil || !res.Success || !res.NoUpdate {
		t.Fatalf("WingetAdapter.Update() = (%+v, %v), want Success=true NoUpdate=true, nil", res, callErr)
	}
	pkgRes, pkgErr := w.UpdatePackage(context.Background(), "gh")
	if pkgErr != nil || !pkgRes.Success || !pkgRes.NoUpdate {
		t.Fatalf("WingetAdapter.UpdatePackage() = (%+v, %v), want Success=true NoUpdate=true, nil", pkgRes, pkgErr)
	}
}
