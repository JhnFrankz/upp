# upp

Cross-platform dev environment updater. One binary to update all your development tools on Linux, macOS, and Windows.

upp detects installed tools, checks for updates, and applies them safely with interactive confirmation. It ships official adapters for the most common package and runtime managers (apt, brew, pacman, npm, pnpm, nvm, bun, uv, gh, docker, go, opencode, winget, scoop) and lets you define custom tools in a TOML config.

## Features

- **Cross-platform**: Linux (amd64, arm64), macOS (Intel, Apple Silicon), Windows (amd64, arm64)
- **Official adapters**: apt, brew, pacman, npm, pnpm, nvm, bun, uv, gh, docker, go, opencode, winget, scoop
- **Custom tools**: define your own update commands in `config.toml`
- **Security**: trust levels, risk classification, and confirmation prompts for custom tools
- **CI mode**: non-interactive, exits non-zero on failure (`--ci`)
- **Dry run**: preview updates without applying (`-n`, `--dry-run`)
- **Verbose diagnostics**: subprocess failure details on demand (`-v`, `--verbose`)
- **Filtering**: `--only` to target specific tools
- **Dotfiles-friendly**: standard TOML configuration at `~/.config/upp/config.toml`

### Supported Tools

| Tool | Platforms | Update Command | Policy | Privileges |
|------|-----------|----------------|--------|------------|
| apt | Linux | `sudo apt install -y --only-upgrade apt` | Policy: Gated | Privileges: sudo |
| brew | Linux, macOS | `brew update` | Policy: AlwaysUpdate | Privileges: None |
| pacman | Linux | `sudo pacman -S --noconfirm pacman` | Policy: Gated | Privileges: sudo |
| winget | Windows | `winget upgrade --id Microsoft.AppInstaller --exact --accept-source-agreements --accept-package-agreements --disable-interactivity` | Policy: AlwaysUpdate | Privileges: None |
| scoop | Windows | `scoop update scoop` | Policy: AlwaysUpdate | Privileges: None |
| nvm | Linux, macOS | `nvm install --lts --default` | Policy: Gated | Privileges: None |
| npm | Linux, macOS, Windows | `npm update -g` | Policy: Gated | Privileges: None |
| pnpm | Linux, macOS, Windows | `pnpm update -g` | Policy: Gated | Privileges: None |
| bun | Linux, macOS, Windows | `bun upgrade` | Policy: AlwaysUpdate | Privileges: None |
| uv | Linux, macOS, Windows | `uv self update && uv tool upgrade --all` | Policy: Gated | Privileges: None |
| gh | Linux, macOS, Windows | `→ apt / pacman / brew / winget` | Policy: AlwaysUpdate | Privileges: None |
| docker | Linux, macOS, Windows | `→ apt / pacman / brew / winget` | Policy: AlwaysUpdate | Privileges: None |
| go | Linux, macOS, Windows | `manual binary replace (or apt/pacman) / → brew / winget` | Policy: Gated / AlwaysUpdate | Privileges: sudo (Linux manual) / None |
| opencode | Linux, macOS, Windows | `opencode update` | Policy: AlwaysUpdate | Privileges: None |

## Installation

### Automated script (Linux & macOS)

The recommended way to install `upp`. It automatically detects your operating system and CPU architecture, downloads the latest matching release, verifies its SHA-256 checksum against `checksums.txt`, and installs the binary:

```bash
curl -fsSL https://raw.githubusercontent.com/JhnFrankz/upp/main/scripts/install.sh | bash
```

**Non-root / user installation** (recommended for dotfiles or systems without `sudo`):

```bash
curl -fsSL https://raw.githubusercontent.com/JhnFrankz/upp/main/scripts/install.sh | INSTALL_DIR="$HOME/.local/bin" bash
```

> Ensure `$HOME/.local/bin` is in your `$PATH`. You can also pin a specific release using `VERSION=v0.8.0`.

### Windows (PowerShell)

The recommended way to install `upp` on Windows. It automatically detects your architecture (x64 / arm64), downloads the latest matching release, verifies its SHA-256 checksum, places `upp.exe` in `$env:LOCALAPPDATA\upp\bin`, and adds it to your user PATH:

```powershell
irm https://raw.githubusercontent.com/JhnFrankz/upp/main/scripts/install.ps1 | iex
```

You can also pin a specific release using `$env:VERSION = "v0.8.0"` or customize the directory with `$env:INSTALL_DIR`.

### Go Install

If you have Go 1.22+ installed:

```bash
go install github.com/JhnFrankz/upp/cmd/upp@latest
```

### Manual download

Precompiled binaries for all supported platforms are published on the [GitHub Releases](https://github.com/JhnFrankz/upp/releases/latest) page:

- **Linux**: `upp-linux-amd64.tar.gz`, `upp-linux-arm64.tar.gz`
- **macOS**: `upp-darwin-arm64.tar.gz` (Apple Silicon), `upp-darwin-amd64.tar.gz` (Intel)
- **Windows**: `upp-windows-amd64.zip`, `upp-windows-arm64.zip`
- **Checksums**: `checksums.txt` (SHA-256 for all packages)

### Build from source

```bash
git clone https://github.com/JhnFrankz/upp.git
cd upp
make build
# binary: ./upp (or run `make install` to place in /usr/local/bin)
```

## Quick start

Running bare `upp` displays a welcome dashboard and quick reference:

```bash
# Welcome dashboard & command reference
upp

# Apply updates to all enabled tools
upp update

# Preview pending updates without applying (read-only)
upp update -n

# List detected tools and their status
upp list
```

If you want to pin or customize the detected setup (enable/disable tools,
platform restrictions, custom tools), generate a config with the
interactive wizard:

```bash
upp init
```

## Commands

### Commands

| Command | Description | Interactive | Modifies system |
|---------|-------------|-------------|-----------------|
| `upp update` | Apply updates for all enabled tools | Yes | Yes |
| `upp update -n` | Preview pending updates without executing (read-only query surface) | No | No |
| `upp list` | List detected tools and their status | No | No |

In a terminal, `upp update` shows an interactive selection of pending updates before executing: ↑/↓ to move, Space to toggle a tool, `a`/`n` to select all/none, Enter to update the selected set, Esc or `q` to cancel (nothing updated, exit 0). The selector is skipped in `--ci`, `--quiet`, `--dry-run`, and non-TTY runs — those behave exactly as before.

### Maintenance

| Command | Description | Interactive | Modifies system |
|---------|-------------|-------------|-----------------|
| `upp init` | First-run wizard: detect tools, generate `~/.config/upp/config.toml` | Yes | Yes (creates config) |
| `upp self-update` | Update the upp binary itself (checks, verifies, asks for confirmation) | Yes (confirm) | Yes (replaces binary) |
| `upp uninstall` | Remove upp: binary, historical backups, config, and cache directories (Zero-Sudo best-effort with interactive confirmation [y/N]) | Yes (confirm) | Yes (deletes files) |
| `upp doctor` | Run environment diagnostics (config, lock, tool paths, network) | No | No |

## Self-update

`upp self-update` replaces the upp binary itself with the latest release: it checks the newest release over HTTPS, streams the download and verifies the SHA-256 against `checksums.txt`, and asks for confirmation before an atomic replace (with a timestamped `.backup.<ts>` of the previous binary). It never uses `sudo`; if the install directory is not writable, it tells you to make it writable or install under your home directory.

- **Deny paths**: non-TTY stdin or `--ci` deny the update with a clear message and exit non-zero — never hang, auto-proceed, or silently skip. Decline at the prompt = no changes, exit 0.
- **Flags**: `self-update` accepts no flags in v1; `--only` is ignored. `--quiet` does not suppress the confirmation prompt.
- **Limits**: development/dirty builds never claim updates (release builds only), and releases must ship `checksums.txt` or the update fails closed.

## Flags

### Global flags

Available on every command:

| Flag | Shorthand | Description |
|------|-----------|-------------|
| `--quiet` | `-q` | Reduce output to essential status only (summary still shown) |
| `--verbose` | `-v` | Enable verbose output and diagnostic details |
| `--ci` | | Non-interactive mode: no prompts, exit non-zero on failure |
| `--only <tools>` | | Process only these tools (comma-separated) |

Root-only flag: `--version` prints the upp version and exits (only valid on `upp --version`, not on subcommands).

> Former `--manager apt --skip docker` group filtering is now expressed as `--only gh`.

### Command-specific flags

| Command | Flag | Shorthand | Description |
|---------|------|-----------|-------------|
| `update` | `--dry-run` | `-n` | Preview updates without applying |
| `uninstall` | `--dry-run` | `-n` | List what `upp uninstall` would remove without deleting anything |
| `uninstall` | `--yes` | `-y` | Confirm uninstallation without interactive prompt (required in non-interactive / CI runs) |
| `doctor` | `--no-network` | | Skip upstream HTTPS connectivity checks |

## Configuration

Config file: `~/.config/upp/config.toml` on Linux/macOS, `%APPDATA%/upp/config.toml` on Windows. Configuration is standard TOML designed to be checked directly into your dotfiles repository (e.g. via Git, chezmoi, stow).

```toml
version = 1

[tools.apt]
enabled = true
platforms = ["linux"]

[tools.brew]
enabled = true
platforms = ["linux", "macos"]

[custom.mytool]
command = "mytool --update"
check_cmd = "mytool --version"
trusted = false
```

### Tool configuration

Each official tool can be enabled or disabled, with optional platform restrictions:

```toml
[tools.npm]
enabled = true
```

### Custom tools

Define your own tools with an update `command` and an optional `check_cmd`:

```toml
[custom.my-cli]
command = "my-cli self-update"
check_cmd = "my-cli --version"
trusted = false  # requires confirmation
```

Custom tools are treated as untrusted by default. See [Security & trust](#security--trust) for how `trusted` affects confirmation.

## Security & trust

upp distinguishes two trust levels:

- **Official**: adapters implemented and maintained by the upp project, shipped with the binary. They only invoke platform-native package managers or known official installers. In interactive mode, official commands classified above `RiskLow` (e.g. `apt`, `pacman`, `uv`, `nvm`, Linux manual `go`) still prompt before executing; in `--ci` mode, official shipped commands proceed automatically.
- **Custom**: user-defined commands from `[custom.*]` in the config. Untrusted by default.

Custom actions above `RiskLow` (and privileged official rows in interactive mode) display the tool name, trust level, command, risk level, and required privileges.

The confirmation matrix below applies to **custom tools** (in `--ci`, any custom command above `RiskLow` fails closed, even when `trusted = true`):

| Risk | Examples | `trusted = false` | `trusted = true` |
|------|----------|-------------------|------------------|
| Low | Non-destructive, no privileges | Proceeds with info | Proceeds with info |
| Medium | May modify system state (`apt remove`, `brew uninstall`, chained commands, file redirects) | Confirmation required | Proceeds with info (fails closed in `--ci`) |
| High | `sudo`, `rm -rf`/`rm -fr`, pipe-to-shell, network to untrusted sources | Confirmation required | Confirmation required |

High-risk operations always require confirmation, regardless of trust. In `--ci` mode no prompts are shown: any custom command or `check_cmd` above `RiskLow` fails closed, even when `trusted = true`.

## Platform support

| Platform | Architecture | Status |
|----------|--------------|--------|
| Linux | x86_64 (amd64) | Supported |
| Linux | ARM64 (aarch64) | Supported |
| macOS | Intel (amd64) | Supported |
| macOS | Apple Silicon (arm64) | Supported |
| Windows | x86_64 (amd64) | Supported |
| Windows | ARM64 (arm64) | Supported |

## Development

### Prerequisites

- Go 1.22+
- Make (optional)

### Build

```bash
# Build for current platform
make build

# Cross-compile for all platforms
make build-all

# Install to /usr/local/bin (override with PREFIX=/custom/path)
make install
```

### Test

```bash
# Run all tests
make test

# Run tests with verbose output
make test-verbose

# Run tests with race detector
make test-race

# Run tests with coverage
make test-cover
```

### Lint and format

```bash
make lint    # golangci-lint (falls back to go vet)
make fmt     # gofmt -s -w
make vet     # go vet
make tidy    # go mod tidy
```

### Clean and help

```bash
make clean   # remove build artifacts (dist/, binary, coverage)
make help    # list all targets
```

### Smoke test

```bash
make smoke
```

### CI

`.github/workflows/ci.yml` runs on every push/PR: vet, a gofmt format gate, unit and race tests, a build, and the smoke test, plus golangci-lint (v2.13.2) in a separate job. On version tags (`v*`) the release job (after `test`, `test-macos`, and `lint` pass) builds the assets and publishes the GitHub Release; a manual dispatch builds and uploads the assets as artifacts without publishing.

### Release

```bash
make publish VERSION=v0.2.0
```

Publishing is one command. `make publish` checks the guards first — working tree clean, current branch `main`, `VERSION` matching `vX.Y.Z`, and the tag absent locally and on `origin` — aborting with `ERROR:` and creating nothing if any fails. It then creates the annotated tag `vX.Y.Z` and pushes it. The tag message becomes the release notes: the first line is the summary, the following lines become the `## What's new` bullets. CI then builds the assets and completes the release (title `upp vX.Y.Z — <summary>`, `## Assets`, checksums warning). If CI fails after the tag push, retract the unpublished tag (`git tag -d vX.Y.Z && git push origin :refs/tags/vX.Y.Z`), fix, and re-publish; a published tag is never retracted.

```bash
make release
```

Builds cross-platform assets into `dist/` and generates `checksums.txt` (sha256, one line per archive — the format `upp self-update` verifies). CI runs it automatically; it never tags or publishes.

## License

MIT License. See [LICENSE](LICENSE) for details.
