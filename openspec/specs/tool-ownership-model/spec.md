# Tool Ownership Model Specification

## Purpose

Define how each tool adapter declares its owning manager per platform, and how a manager adapter reports the set and count of tools it owns. This lets owned tools (gh, docker, go) group under their owning manager instead of appearing as independent update rows, and delegate their update to the owning manager.

## Requirements



### Requirement: Tool Ownership Declaration

Every tool adapter MUST declare its owning manager per platform through `ToolInfo`. A tool's `ToolInfo` MUST carry a `Manager` map keyed by platform and a `Kind` (`KindManager` for manager adapters, `KindTool` for owned tools). Ownership is per-platform: the same tool MAY be owned by different managers on different platforms. On Linux, `gh` and `docker` dynamically resolve their package manager: when `apt` is absent and `pacman` is present on PATH, they resolve to `pacman` (with package names `github-cli` and `docker` respectively); otherwise they default to `apt` (with package names `gh` and `docker-ce`).

| Tool | Linux | macOS | Windows |
|------|-------|-------|---------|
| gh | apt / pacman | brew | winget |
| docker | apt / pacman | brew | winget |
| go | apt (`golang-go`) / pacman (`go`) for `/usr/bin`/`/bin` installs; standalone manual swap for `/usr/local/go` | brew | winget |

Manager adapters (apt, brew, pacman, winget, scoop) MUST declare `KindManager`. Tools with no resolving owner on a platform (nvm, npm, pnpm, bun, opencode, and manual `/usr/local/go` on Linux) MUST remain standalone (`KindTool`, no `Manager` entry).

| Scenario | GIVEN | WHEN | THEN |
|----------|-------|------|------|
| gh owner per platform | Platform is macOS | `gh.list()` | `Manager["macos"]="brew"` |
| docker owner per platform | Platform is Windows | `docker.list()` | `Manager["windows"]="winget"` |
| gh Linux apt default | Platform is Linux, apt is present | `gh.Info()` | `Manager["linux"]="apt"`, `ManagerPackage["linux"]="gh"` |
| gh Linux pacman fallback | Platform is Linux, apt is absent and pacman is present | `gh.Info()` | `Manager["linux"]="pacman"`, `ManagerPackage["linux"]="github-cli"` |
| docker Linux apt default | Platform is Linux, apt is present | `docker.Info()` | `Manager["linux"]="apt"`, `ManagerPackage["linux"]="docker-ce"` |
| docker Linux pacman fallback | Platform is Linux, apt is absent and pacman is present | `docker.Info()` | `Manager["linux"]="pacman"`, `ManagerPackage["linux"]="docker"` |
| go Linux standalone | Platform is Linux | `go.list()` | `Kind=KindTool`; no `Manager["linux"]` |
| apt declares manager | apt adapter queried | `apt.list()` | `Kind=KindManager` |
| pacman declares manager | pacman adapter queried | `pacman.list()` | `Kind=KindManager` |
| custom tool with manager declares ownership | Custom tool configured with `manager = "brew"` and `package = "ripgrep"` | `custom.Info()` | `Manager` populated for linux/macos/windows with `"brew"`, `ManagerPackage` populated with `"ripgrep"`, `Platforms` is `["linux", "macos", "windows"]` |
| custom tool default package | Custom tool `rg` configured with `manager = "brew"` and no `package` | `custom.Info()` | `ManagerPackage` defaults to tool ID `"rg"` |

### Requirement: Manager Owned-Tool Cardinality

A manager adapter MUST report the set and count of tools it owns on the current platform from per-platform owner declarations. The owned set MUST be derived from owner declarations, not hardcoded per platform.

| Scenario | GIVEN | WHEN | THEN |
|----------|-------|------|------|
| brew owns three on macOS | Platform macOS | brew ownership resolved | Owns gh, docker, go |
| apt owns two on Linux | Platform Linux, apt present | apt ownership resolved | Owns gh, docker |
| winget owns three on Windows | Platform Windows | winget ownership resolved | Owns gh, docker, go |
| pacman owns zero official tools when apt is present | Platform Linux, apt present | pacman ownership resolved | Owns 0 official tools |
| pacman owns two official tools when apt is absent | Platform Linux, apt absent, pacman present | pacman ownership resolved | Owns gh, docker |

### Requirement: Resolved Owner Update Delegation

Given an owned tool (`gh`, `docker`, `go`, or custom tool declaring `manager`) and host platform, the application engine MUST resolve the owning manager adapter during adapter discovery (`Resolve`) and update planning (`Plan`); the owned tool's `Update()` method MUST delegate execution to the resolved manager adapter's `PackageUpdater` interface via `UpdatePackage(pkg)`, supplying the platform-resolved package name mapped for that manager (e.g. `gh` on apt/brew, `GitHub.cli` on winget, `github-cli` on pacman, `docker-ce` on apt, `docker` on pacman/brew, `Docker.DockerDesktop` on winget, `go`/`golang-go`/`GoLang.Go`, or configured custom package name). Package manager adapters declaring `KindManager` (`apt`, `brew`, `pacman`, `winget`, `scoop`) MUST implement `PackageChecker` (`CheckPackage(pkg)`) and `PackageUpdater` (`UpdatePackage(pkg)`). While Scoop does not declare default ownership over official tools in the catalog (managing its own update by default), it implements both `PackageChecker` and `PackageUpdater` to support custom tool delegation (`manager = "scoop"`). A tool with no resolving owner on the host platform (such as `go` on Linux, or standalone tools like `nvm`, `pnpm`, `bun`) MUST use its own adapter's update path.

| Scenario | GIVEN | WHEN | THEN |
|----------|-------|------|------|
| gh delegates on Linux (apt) | Platform Linux, gh enabled, owned by apt | `gh.Update()` | Delegates to `apt.(PackageUpdater).UpdatePackage("gh")` with package name `gh` |
| gh delegates on Linux (pacman) | Platform Linux, gh enabled, owned by pacman | `gh.Update()` | Delegates to `pacman.(PackageUpdater).UpdatePackage("github-cli")` with package name `github-cli` |
| gh delegates on Windows (winget) | Platform Windows, gh enabled, owned by winget | `gh.Update()` | Delegates to `winget.(PackageUpdater).UpdatePackage("GitHub.cli")` with package ID `GitHub.cli` |
| docker delegates on Linux (pacman) | Platform Linux, docker enabled, owned by pacman | `docker.Update()` | Delegates to `pacman.(PackageUpdater).UpdatePackage("docker")` with package name `docker` |
| docker delegates on macOS | Platform macOS, docker enabled, owned by brew | `docker.Update()` | Delegates to `brew.(PackageUpdater).UpdatePackage("docker")` with formula `docker` |
| docker delegates on Windows | Platform Windows, docker enabled, owned by winget | `docker.Update()` | Delegates to `winget.(PackageUpdater).UpdatePackage("Docker.DockerDesktop")` with package ID `Docker.DockerDesktop` |
| go delegates on macOS | Platform macOS, go enabled, owned by brew | `go.Update()` | Delegates to `brew.(PackageUpdater).UpdatePackage("go")` with formula `go` |
| go standalone on Linux | Platform Linux, go enabled (no owner on Linux) | `go.Update()` | Uses native Go adapter update path without manager delegation |
| PackageUpdater interface assertion | Owned tool resolved to manager adapter | `tool.Update()` | Asserts manager implements `PackageUpdater` and executes `UpdatePackage(pkg)`, returning error if assertion fails or update errors |
| pacman implements PackageUpdater | Custom tool configured with `manager = "pacman"` and package `ripgrep` | `tool.Update()` | Asserts pacman implements `PackageUpdater` and delegates to `pacman.UpdatePackage("ripgrep")` |
| pacman implements PackageChecker | Custom tool configured with `manager = "pacman"` and package `ripgrep` | `tool.Check()` | Asserts pacman implements `PackageChecker` and delegates to `pacman.CheckPackage("ripgrep")` |
| scoop implements PackageUpdater | Custom tool configured with `manager = "scoop"` and package `ripgrep` | `tool.Update()` | Asserts scoop implements `PackageUpdater` and delegates to `scoop.UpdatePackage("ripgrep")` |
| scoop implements PackageChecker | Custom tool configured with `manager = "scoop"` and package `ripgrep` | `tool.Check()` | Asserts scoop implements `PackageChecker` and delegates to `scoop.CheckPackage("ripgrep")` |
| custom tool dry-run with PackageUpdater | Custom tool configured with `manager = "brew"` | `tool.Update(ctx, true)` | Returns `Result{Success: true, Before: c.command, After: c.command}` without calling manager |
| Engine centralized resolution | Owned tool evaluated during `Resolve` and `Plan` | `engine.Resolve()` / `engine.Plan()` | Owning manager and effective policies resolved centrally by the application engine |

(Previously: manager resolution and effective update policy derivation were performed ad-hoc across `internal/cli` functions `buildAdapterList`, `resolvingOwner`, and `resolveEffectiveUpdatePolicy` during CLI update execution loops; resolution is now centralized within `internal/engine`.)

### Requirement: Centralized Ownership Resolution

The application engine MUST centralize custom tool manager binding, owner resolution, and effective update policy inheritance within `internal/engine`.

1. **Custom Tool Manager Binding**: During `engine.Resolve`, when a configured custom tool declares an owning manager (`custom.Manager != ""`), the engine MUST look up the declared manager name among active platform official adapters. If a matching official adapter exists and declares `KindManager`, the engine MUST bind the manager adapter as the custom tool's owner (`managerArgs`) and pass the configured `custom.Package` (defaulting to tool ID). If `custom.Manager` is a known catalog manager (`catalog.IsManager`) that is disabled in configuration or unavailable on the host platform, the resolver MUST fail closed via an unavailable-manager adapter (never falling back to raw custom execution). Only unrecognized manager names MUST resolve as standalone with a warning.
2. **Effective Policy Inheritance**: During `engine.Plan`, for every owned tool (official or custom) that resolves to an owning manager on the host platform, the engine MUST apply the owning manager's `UpdatePolicy` to govern update planning:
   - If the owning manager declares `PolicyGated`, the owned tool MUST be planned for update (`Updates`) only when its check reported `UpdateAvailable == true`; otherwise it MUST be categorized as `Current`.
   - If the owning manager declares `PolicyAlwaysUpdate`, the owned tool MUST be planned for update (`Updates`) unconditionally.
   - The owned tool's own declared `UpdatePolicy` MUST be inert.
3. **Decoupled Presentation**: The CLI presentation layer MUST NOT implement independent manager ownership resolution or policy inheritance logic, delegating resolution and planning entirely to `engine.Engine`.

| Scenario | GIVEN | WHEN | THEN |
|----------|-------|------|------|
| Custom tool manager bound in Resolve | Custom tool with `manager = "brew"` on macOS | `engine.Resolve(Filter{})` | `brew` manager adapter bound to custom tool as owner |
| Custom tool disabled/off-platform known manager | Custom tool with `manager = "brew"` on Windows or disabled `manager = "apt"` on Linux | `engine.Resolve(Filter{})` | Fails closed via unavailable-manager adapter; never falls back to raw custom command |
| Custom tool unknown manager in Resolve | Custom tool with `manager = "unknown"` | `engine.Resolve(Filter{})` | Custom tool resolves as standalone with a warning |
| Custom tool package bound in Resolve | Custom tool with `manager = "brew"` and `package = "ripgrep"` | `engine.Resolve(Filter{})` | `custom.Package()` equals `"ripgrep"` on resolved adapter |
| Owned tool inherits Gated policy in Plan | `gh` owned by `apt` (`PolicyGated`) on Linux with candidate available | `engine.Plan(outcomes, Filter{})` | `gh` planned for update in `UpdatePlan.Updates` |
| Owned tool inherits Gated policy current | `gh` owned by `apt` (`PolicyGated`) on Linux with candidate current | `engine.Plan(outcomes, Filter{})` | `gh` categorized into `UpdatePlan.Current` |
| Owned tool inherits AlwaysUpdate in Plan | `gh` owned by `brew` (`PolicyAlwaysUpdate`) on macOS | `engine.Plan(outcomes, Filter{})` | `gh` planned for update unconditionally in `UpdatePlan.Updates` |
| Owned declared policy inert | Owned tool declares `PolicyAlwaysUpdate` but manager is `PolicyGated` without updates | `engine.Plan(outcomes, Filter{})` | Manager's `PolicyGated` takes precedence; tool categorized as `Current` |

### Requirement: Resolved-Owner Group Bulk Update

Given a manager and platform, the system MUST be able to update that manager's resolving owned set as one group. The group update MUST enumerate the manager's owned tools (from owner declarations and configured custom tools), MUST check each owned tool's package availability via `PackageChecker`, and MUST run each owned tool's per-manager package command via `PackageUpdater`. The manager's own self-only row MUST remain distinct from the group.

| Scenario | GIVEN | WHEN | THEN |
|----------|-------|------|------|
| brew group on macOS | Platform macOS, brew owns gh, docker, go | Group update for brew | Runs brew's package commands for gh, docker, go |
| apt group on Linux | Platform Linux, apt owns gh, docker | Default `upp update` group update for apt | Group updates gh and docker |
| Manager self distinct | Platform Linux, apt group update | Group update for apt | Owned tools updated via package commands; apt self handled separately |
| pacman empty group when apt present | Platform Linux, apt present, pacman owns 0 official tools, no custom pacman tools | `upp update` group update for pacman | Group update skipped without error |
| pacman group when apt absent | Platform Linux, apt absent, pacman owns gh and docker | `upp update` group update for pacman | Group updates gh (github-cli) and docker |
| pacman custom tools group | Platform Linux, custom tools configured with `manager = "pacman"` | Group update for pacman | Runs `pacman.UpdatePackage(pkg)` for each outdated tool; pacman self-update handled separately |

(Previously: the group update excluded any owned tool named by `--skip`; the `--skip` flag is removed and the exclusion clause is dropped with it.)
