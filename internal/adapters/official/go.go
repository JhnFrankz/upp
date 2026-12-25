package official

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
)

// GoAdapter manages Go across platforms.
// Linux: manual binary replace or apt/pacman delegation, macOS: brew, Windows: winget.
type GoAdapter struct{}

func (a *GoAdapter) Name() string { return "go" }

func (a *GoAdapter) Detect() bool {
	return lookPath("go")
}

func (a *GoAdapter) linuxOwnerFor(bin string) (adapters.Adapter, string) {
	if runtimeGOOSFn() != "linux" {
		return nil, ""
	}
	if bin == "/usr/bin/go" || strings.HasPrefix(bin, "/usr/bin/") || bin == "/bin/go" || strings.HasPrefix(bin, "/bin/") {
		if lookPath("apt") {
			return AdapterByName("apt"), "golang-go"
		}
		if lookPath("pacman") {
			return AdapterByName("pacman"), "go"
		}
	}
	return nil, ""
}

func (a *GoAdapter) CurrentVersion(ctx context.Context) (string, error) {
	return extractGoVersion(commandOutput(ctx, "go", "version")), nil
}

func (a *GoAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: go is not installed", adapters.ErrNotInstalled)
	}

	current, _ := a.CurrentVersion(ctx)

	plat, _ := platform.NormalizeOS(runtimeGOOSFn())
	if owner := resolveOwnerForAdapter(a, plat); owner != nil {
		return DelegatedCheck(ctx, a, current)
	}

	latest := current
	updateAvailable := false

	if runtimeGOOSFn() == "linux" && !isStandardGoPath(goBinaryPathFn()) {
		return adapters.UpdateInfo{
			CurrentVersion:  current,
			LatestVersion:   current,
			UpdateAvailable: false,
		}, nil
	}

	raw, err := goDevVersionFn(ctx)
	if err != nil {
		return adapters.UpdateInfo{}, fmt.Errorf("go latest version check failed: %w", err)
	}
	if raw != "" {
		if v := extractGoVersion(raw); v != "" {
			latest = v
			updateAvailable = current != "" && semverCompare(current, latest)
		}
	}

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: updateAvailable,
	}, nil
}

// goLinuxUpdateCmd declares the structured privileged swap for manual Go updates on Linux.
const goLinuxUpdateCmd = "sudo mv /usr/local/go /usr/local/go.bak && sudo mv ... /usr/local/go && sudo rm -rf /usr/local/go.bak"

var goEvalSymlinksFn = filepath.EvalSymlinks

func isStandardGoPath(bin string) bool {
	if bin == "/usr/local/go/bin/go" {
		return true
	}
	if resolved, err := goEvalSymlinksFn(bin); err == nil && resolved == "/usr/local/go/bin/go" {
		return true
	}
	return false
}

func (a *GoAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: go is not installed", adapters.ErrNotInstalled)
	}

	plat, _ := platform.NormalizeOS(runtimeGOOSFn())
	if owner := resolveOwnerForAdapter(a, plat); owner != nil {
		return DelegatedUpdate(ctx, a, dryRun)
	}

	before := extractGoVersion(commandOutput(ctx, "go", "version"))

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	privileges := []string{"sudo"}

	if runtimeGOOSFn() != "linux" {
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("unsupported platform: %s", runtimeGOOSFn()),
		}, nil
	}

	bin := goBinaryPathFn()
	if !isStandardGoPath(bin) {
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("cannot update go: active binary is at %q, but manual update only manages standard /usr/local/go installations", bin),
			Privileges: privileges,
		}, nil
	}

	rel, err := goReleaseFn(ctx, runtimeGOOSFn(), runtime.GOARCH)
	if err != nil {
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: %w", err),
			Privileges: privileges,
		}, nil
	}

	tmpDir, err := os.MkdirTemp("", "upp-go-update-*")
	if err != nil {
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: %w", err),
			Privileges: privileges,
		}, nil
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	archivePath := filepath.Join(tmpDir, rel.Filename)
	if err := goDownloadAndVerifyFn(ctx, rel, archivePath); err != nil {
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: %w", err),
			Privileges: privileges,
		}, nil
	}

	if err := goExtractTarballFn(archivePath, tmpDir); err != nil {
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: %w", err),
			Privileges: privileges,
		}, nil
	}

	stagedDir := filepath.Join(tmpDir, "go")
	if err := goStagedValidFn(stagedDir); err != nil {
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: %w", err),
			Privileges: privileges,
		}, nil
	}

	// Stage on the same filesystem as /usr/local/go so the final swap is an
	// atomic rename(2) rather than a cross-FS copy from /tmp.
	localStage := fmt.Sprintf("/usr/local/.upp-go-staging-%d-%d", os.Getpid(), time.Now().UnixNano())
	cleanupStage := func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cleanCancel()
		_, _, _ = runCmdArgsUpdate(cleanCtx, "sudo", "rm", "-rf", localStage)
	}

	if _, stderr, err := runCmdArgsUpdate(ctx, "sudo", "mv", stagedDir, localStage); err != nil || hasFatalStderr(stderr) {
		errMsg := err
		if errMsg == nil {
			errMsg = fmt.Errorf("%s", truncate(stderr, 200))
		}
		// Skip privileged cleanup if staging never ran (e.g. Ctrl-C or sudo -v
		// auth failure) so we never re-prompt sudo -v for a nonexistent path.
		if ctx.Err() == nil && goStageExistsFn(localStage) {
			cleanupStage()
		}
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: failed to stage %s: %w", localStage, errMsg),
			Stderr:     stderr,
			Privileges: privileges,
		}, nil
	}

	if _, stderr, err := runCmdArgsUpdate(ctx, "sudo", "chown", "-R", "0:0", localStage); err != nil || hasFatalStderr(stderr) {
		errMsg := err
		if errMsg == nil {
			errMsg = fmt.Errorf("%s", truncate(stderr, 200))
		}
		cleanupStage()
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: failed to set ownership on %s: %w", localStage, errMsg),
			Stderr:     stderr,
			Privileges: privileges,
		}, nil
	}

	if _, stderr, err := runCmdArgsUpdate(ctx, "sudo", "chmod", "-R", "go+rX,go-w", localStage); err != nil || hasFatalStderr(stderr) {
		errMsg := err
		if errMsg == nil {
			errMsg = fmt.Errorf("%s", truncate(stderr, 200))
		}
		cleanupStage()
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      fmt.Errorf("go update failed: failed to set permissions on %s: %w", localStage, errMsg),
			Stderr:     stderr,
			Privileges: privileges,
		}, nil
	}

	backedUp := false
	if goTargetExistsFn() {
		_, rmStderr, rmErr := runCmdArgsUpdate(ctx, "sudo", "rm", "-rf", "/usr/local/go.bak")
		if rmErr != nil || hasFatalStderr(rmStderr) {
			errMsg := rmErr
			if errMsg == nil {
				errMsg = fmt.Errorf("%s", truncate(rmStderr, 200))
			}
			cleanupStage()
			return adapters.Result{
				Success:    false,
				Before:     before,
				After:      before,
				Error:      fmt.Errorf("go update failed: failed to remove stale backup /usr/local/go.bak: %w", errMsg),
				Stderr:     rmStderr,
				Privileges: privileges,
			}, nil
		}
		_, stderr, err := runCmdArgsUpdate(ctx, "sudo", "mv", "/usr/local/go", "/usr/local/go.bak")
		if err != nil || hasFatalStderr(stderr) {
			errMsg := err
			if errMsg == nil {
				errMsg = fmt.Errorf("%s", truncate(stderr, 200))
			}
			cleanupStage()
			return adapters.Result{
				Success:    false,
				Before:     before,
				After:      before,
				Error:      fmt.Errorf("go update failed: %w", errMsg),
				Stderr:     stderr,
				Privileges: privileges,
			}, nil
		}
		backedUp = true
	}

	_, stderr, err := runCmdArgsUpdate(ctx, "sudo", "mv", localStage, "/usr/local/go")
	if err != nil || hasFatalStderr(stderr) {
		errMsg := err
		if errMsg == nil {
			errMsg = fmt.Errorf("%s", truncate(stderr, 200))
		}
		updateErr := fmt.Errorf("go update failed: %w", errMsg)
		cleanupStage()
		if backedUp {
			rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			// Remove any partial target directory first and use GNU `mv -T` so
			// /usr/local/go.bak can never be nested inside /usr/local/go/go.bak.
			_, _, _ = runCmdArgsUpdate(rbCtx, "sudo", "rm", "-rf", "/usr/local/go")
			_, rbStderr, rbErr := runCmdArgsUpdate(rbCtx, "sudo", "mv", "-T", "/usr/local/go.bak", "/usr/local/go")
			rbCancel()
			if rbErr != nil || hasFatalStderr(rbStderr) {
				rbErrMsg := rbErr
				if rbErrMsg == nil {
					rbErrMsg = fmt.Errorf("%s", truncate(rbStderr, 200))
				}
				updateErr = fmt.Errorf("go update failed: %w (rollback of /usr/local/go.bak also failed: %v)", errMsg, rbErrMsg)
			}
		}
		return adapters.Result{
			Success:    false,
			Before:     before,
			After:      before,
			Error:      updateErr,
			Stderr:     stderr,
			Privileges: privileges,
		}, nil
	}

	if backedUp {
		_, _, _ = runCmdArgsUpdate(ctx, "sudo", "rm", "-rf", "/usr/local/go.bak")
	}

	after := extractGoVersion(commandOutput(ctx, "go", "version"))
	return adapters.Result{
		Success:    true,
		Before:     before,
		After:      after,
		Privileges: privileges,
	}, nil
}

var (
	goManager        = map[string]string{"macos": "brew", "windows": "winget"}
	goManagerPackage = map[string]string{"macos": "go", "windows": "GoLang.Go"}
	goInfo           = adapters.ToolInfo{
		ID:             "go",
		Name:           "Go",
		Platforms:      platformsLinuxMacOSWindows,
		Trust:          security.TrustOfficial,
		UpdatePolicy:   adapters.PolicyAlwaysUpdate,
		Kind:           adapters.KindTool,
		Manager:        goManager,
		ManagerPackage: goManagerPackage,
		// Command is the exact string Update() runs on Linux, declared so the
		// plan's RiskCommand and the confirmation gate see what actually
		// executes. On macOS and Windows go is owned (Manager above), so the
		// plan takes the owning manager's command and never reads this field.
		Command: goLinuxUpdateCmd,
	}

	// goInfoUnmanaged is returned when Go is installed outside any supported
	// manager or standard /usr/local/go path (e.g. non-standard Linux binary,
	// macOS without brew, Windows without winget). PolicyGated prevents
	// engine.Plan from scheduling an update that always fails, and empty
	// Manager/ManagerPackage prevent Plan from overriding PolicyGated with an
	// absent manager (F-22).
	goInfoUnmanaged = adapters.ToolInfo{
		ID:           "go",
		Name:         "Go",
		Platforms:    platformsLinuxMacOSWindows,
		Trust:        security.TrustOfficial,
		UpdatePolicy: adapters.PolicyGated,
		Kind:         adapters.KindTool,
	}

	goManagerApt        = map[string]string{"linux": "apt", "macos": "brew", "windows": "winget"}
	goManagerPackageApt = map[string]string{"linux": "golang-go", "macos": "go", "windows": "GoLang.Go"}
	goInfoApt           = adapters.ToolInfo{
		ID:             "go",
		Name:           "Go",
		Platforms:      platformsLinuxMacOSWindows,
		Trust:          security.TrustOfficial,
		UpdatePolicy:   adapters.PolicyGated,
		Kind:           adapters.KindTool,
		Manager:        goManagerApt,
		ManagerPackage: goManagerPackageApt,
	}

	goManagerPacman        = map[string]string{"linux": "pacman", "macos": "brew", "windows": "winget"}
	goManagerPackagePacman = map[string]string{"linux": "go", "macos": "go", "windows": "GoLang.Go"}
	goInfoPacman           = adapters.ToolInfo{
		ID:             "go",
		Name:           "Go",
		Platforms:      platformsLinuxMacOSWindows,
		Trust:          security.TrustOfficial,
		UpdatePolicy:   adapters.PolicyGated,
		Kind:           adapters.KindTool,
		Manager:        goManagerPacman,
		ManagerPackage: goManagerPackagePacman,
	}

	goLinuxOwnerMu       sync.RWMutex
	cachedGoToolInfo     adapters.ToolInfo
	cachedGoToolInfoOK   bool
	cachedGoToolInfoOS   string
	cachedGoToolInfoPath string
)

func (a *GoAdapter) Info() adapters.ToolInfo {
	goos := runtimeGOOSFn()
	if goos != "linux" && goos != "darwin" && goos != "windows" {
		return goInfo
	}
	pathEnv := os.Getenv("PATH")

	goLinuxOwnerMu.RLock()
	if cachedGoToolInfoOK && cachedGoToolInfoOS == goos && cachedGoToolInfoPath == pathEnv {
		info := cachedGoToolInfo
		goLinuxOwnerMu.RUnlock()
		return info
	}
	goLinuxOwnerMu.RUnlock()

	goLinuxOwnerMu.Lock()
	defer goLinuxOwnerMu.Unlock()
	if cachedGoToolInfoOK && cachedGoToolInfoOS == goos && cachedGoToolInfoPath == pathEnv {
		return cachedGoToolInfo
	}
	switch goos {
	case "darwin":
		if !lookPath("brew") {
			cachedGoToolInfo = goInfoUnmanaged
		} else {
			cachedGoToolInfo = goInfo
		}
		cachedGoToolInfoOS = goos
		cachedGoToolInfoPath = pathEnv
		cachedGoToolInfoOK = true
		return cachedGoToolInfo
	case "windows":
		if !lookPath("winget") {
			cachedGoToolInfo = goInfoUnmanaged
		} else {
			cachedGoToolInfo = goInfo
		}
		cachedGoToolInfoOS = goos
		cachedGoToolInfoPath = pathEnv
		cachedGoToolInfoOK = true
		return cachedGoToolInfo
	}
	binPath := goBinaryPathFn()

	// Check standard /usr/local/go (including symlinks such as
	// /usr/bin/go -> /usr/local/go/bin/go) BEFORE checking distro package
	// managers so manual installs symlinked into /usr/bin are not misclassified.
	if isStandardGoPath(binPath) {
		cachedGoToolInfo = goInfo
	} else if owner, pkg := a.linuxOwnerFor(binPath); owner != nil {
		switch owner.Name() {
		case "apt":
			cachedGoToolInfo = goInfoApt
		case "pacman":
			cachedGoToolInfo = goInfoPacman
		default:
			info := goInfo
			mgrMap := make(map[string]string, len(goManager)+1)
			for k, v := range goManager {
				mgrMap[k] = v
			}
			mgrMap["linux"] = owner.Name()
			info.Manager = mgrMap

			pkgMap := make(map[string]string, len(goManagerPackage)+1)
			for k, v := range goManagerPackage {
				pkgMap[k] = v
			}
			pkgMap["linux"] = pkg
			info.ManagerPackage = pkgMap

			info.UpdatePolicy = owner.Info().UpdatePolicy
			info.Command = ""
			cachedGoToolInfo = info
		}
	} else {
		cachedGoToolInfo = goInfoUnmanaged
	}
	cachedGoToolInfoOS = goos
	cachedGoToolInfoPath = pathEnv
	cachedGoToolInfoOK = true
	return cachedGoToolInfo
}

// extractGoVersion extracts the version from "go version go1.22.0 linux/amd64".
func extractGoVersion(output string) string {
	// Format: "go version go1.22.0 linux/amd64"
	rem := output
	for {
		var field string
		field, rem = nextField(rem)
		if field == "" {
			break
		}
		cleaned := strings.Trim(field, "(),:;[]\"'")
		if strings.HasPrefix(cleaned, "go") && len(cleaned) > 2 && cleaned[2] >= '0' && cleaned[2] <= '9' && isVersionLike(cleaned[2:]) {
			return cleaned[2:] // strip "go" prefix
		}
	}
	return extractVersion(output)
}
