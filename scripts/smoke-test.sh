#!/usr/bin/env bash
# smoke-test.sh — Quick smoke test for the upp binary.
# Verifies basic functionality: bare dashboard, --help, --version, list, update --dry-run, init --ci, flag shorthands.
# Exit codes: 0 = all tests passed, 1 = at least one test failed.
#
# Usage:
#   ./scripts/smoke-test.sh          # build and test
#   ./scripts/smoke-test.sh --skip-build  # test existing binary

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(dirname "$SCRIPT_DIR")"
BINARY="$PROJECT_DIR/upp"
PASS=0
FAIL=0
TOTAL=0

# Colors (if terminal supports it)
if [ -t 1 ]; then
    GREEN='\033[0;32m'
    RED='\033[0;31m'
    YELLOW='\033[0;33m'
    NC='\033[0m'
else
    GREEN=''
    RED=''
    YELLOW=''
    NC=''
fi

# --- Helpers ---

pass() {
    PASS=$((PASS + 1))
    TOTAL=$((TOTAL + 1))
    echo -e "  ${GREEN}✓${NC} $1"
}

fail() {
    FAIL=$((FAIL + 1))
    TOTAL=$((TOTAL + 1))
    echo -e "  ${RED}✗${NC} $1"
    if [ -n "${2:-}" ]; then
        echo -e "    ${YELLOW}Output: $2${NC}"
    fi
}

run_test() {
    local name="$1"
    shift
    local output
    local exit_code=0

    output=$("$@" 2>&1) || exit_code=$?

    if [ "$exit_code" -eq 0 ]; then
        pass "$name"
    else
        fail "$name" "exit code: $exit_code"
    fi
}

run_test_with_output() {
    local name="$1"
    local expected="$2"
    shift 2
    local output
    local exit_code=0

    output=$("$@" 2>&1) || exit_code=$?

    if [ "$exit_code" -ne 0 ]; then
        fail "$name" "exit code: $exit_code"
        return
    fi

    if echo "$output" | grep -q "$expected"; then
        pass "$name"
    else
        fail "$name" "expected '$expected' in output"
    fi
}

run_test_exit_code() {
    local name="$1"
    local expected_exit="$2"
    shift 2
    local exit_code=0

    "$@" >/dev/null 2>&1 || exit_code=$?

    if [ "$exit_code" -eq "$expected_exit" ]; then
        pass "$name"
    else
        fail "$name" "expected exit code $expected_exit, got $exit_code"
    fi
}

# --- Build ---

echo ""
echo "upp smoke test"
echo "=============="
echo ""

if [ "${1:-}" != "--skip-build" ]; then
    echo "Building binary..."
    cd "$PROJECT_DIR"
    go build -o upp ./cmd/upp
    echo "Build complete."
    echo ""
fi

if [ ! -x "$BINARY" ]; then
    echo "Binary not found at $BINARY"
    echo "Run without --skip-build, or build manually first."
    exit 1
fi

SMOKE_HOME=""
TMPDIR_BARE=""
TMPDIR_INIT=""

cleanup() {
    rm -rf "$SMOKE_HOME" "$TMPDIR_BARE" "$TMPDIR_INIT"
}
trap cleanup EXIT

# --- Tests ---

echo "Running smoke tests..."
echo ""

# Create a hermetic HOME with all official tools disabled so read-only CLI
# checks (list, update --dry-run, doctor) never invoke host package managers
# or external networks on CI runners.
SMOKE_HOME=$(mktemp -d)
mkdir -p "$SMOKE_HOME/.config/upp"
cat > "$SMOKE_HOME/.config/upp/config.toml" <<'EOF'
version = 1

[tools.apt]
enabled = false

[tools.brew]
enabled = false

[tools.pacman]
enabled = false

[tools.winget]
enabled = false

[tools.scoop]
enabled = false

[tools.nvm]
enabled = false

[tools.npm]
enabled = false

[tools.pnpm]
enabled = false

[tools.bun]
enabled = false

[tools.uv]
enabled = false

[tools.gh]
enabled = false

[tools.docker]
enabled = false

[tools.go]
enabled = false

[tools.opencode]
enabled = false

[custom.smoke-tool]
command = "echo ok"
trusted = true
EOF
export HOME="$SMOKE_HOME"
export XDG_CONFIG_HOME="$SMOKE_HOME/.config"
export XDG_CACHE_HOME="$SMOKE_HOME/.cache"

# Test 1: --help and --version (capture --help once to avoid redundant spawns)
echo "1. Basic flags & 2-group help"
HELP_OUT=""
if HELP_OUT=$("$BINARY" --help 2>&1); then
    pass "upp --help (exit 0)"
else
    fail "upp --help (exit 0)" "non-zero exit code"
fi
if echo "$HELP_OUT" | grep -q "Commands"; then pass "upp --help (Commands group)"; else fail "upp --help (Commands group)" "expected 'Commands' in output"; fi
if echo "$HELP_OUT" | grep -q "Maintenance"; then pass "upp --help (Maintenance group)"; else fail "upp --help (Maintenance group)" "expected 'Maintenance' in output"; fi
if echo "$HELP_OUT" | grep -q "Tool Commands"; then fail "upp --help (no legacy Tool Commands)" "did not expect 'Tool Commands' in output"; else pass "upp --help (no legacy Tool Commands)"; fi
if echo "$HELP_OUT" | grep -q "Config Commands"; then fail "upp --help (no legacy Config Commands)" "did not expect 'Config Commands' in output"; else pass "upp --help (no legacy Config Commands)"; fi
if echo "$HELP_OUT" | grep -q "export"; then fail "upp --help (no export)" "did not expect 'export' in output"; else pass "upp --help (no export)"; fi
if echo "$HELP_OUT" | grep -q "import"; then fail "upp --help (no import)" "did not expect 'import' in output"; else pass "upp --help (no import)"; fi
run_test_with_output "upp --version" "upp version" "$BINARY" --version

# Test 2: Subcommand help
echo ""
echo "2. Subcommand help"
run_test_with_output "upp init --help" "Detect installed tools" "$BINARY" init --help
run_test_with_output "upp update --help" "Process each enabled tool" "$BINARY" update --help
run_test_with_output "upp list --help" "Show all tools available" "$BINARY" list --help
run_test_with_output "upp self-update --help" "Check for a newer upp release" "$BINARY" self-update --help
run_test_with_output "upp uninstall --help" "Completely uninstall upp" "$BINARY" uninstall --help

# Test 3: Bare dashboard
echo ""
echo "3. Bare invocation dashboard"
TMPDIR_BARE=$(mktemp -d)
export HOME="$TMPDIR_BARE"
run_test_with_output "bare upp (no config -> guidance)" "No configuration found" "$BINARY"
run_test_with_output "bare upp (no config -> prompt init)" "upp init" "$BINARY"
mkdir -p "$TMPDIR_BARE/.config/upp"
printf 'version = 1\n' > "$TMPDIR_BARE/.config/upp/config.toml"
run_test_with_output "bare upp (with config -> dashboard banner)" "upp" "$BINARY"
run_test_with_output "bare upp (with config -> commands guide)" "Commands:" "$BINARY"
export HOME="$SMOKE_HOME"
rm -rf "$TMPDIR_BARE"
TMPDIR_BARE=""

# Test 4: list command
echo ""
echo "4. List command"
run_test_with_output "upp list (shows smoke-tool)" "smoke-tool" "$BINARY" list

# Test 5: read-only query surface (update --dry-run); check is pruned
echo ""
echo "5. Read-only query surface"
run_test_with_output "upp update --dry-run (query header)" "Dry run" "$BINARY" update --dry-run
run_test_exit_code "upp check (pruned, exit 1)" 1 "$BINARY" check

# Test 6: init --ci (creates config)
echo ""
echo "6. Init --ci"
TMPDIR_INIT=$(mktemp -d)
export HOME="$TMPDIR_INIT"
run_test "upp init --ci" "$BINARY" init --ci
export HOME="$SMOKE_HOME"

# Verify config was created
CONFIG_DIR="$TMPDIR_INIT/.config/upp"
if [ -f "$CONFIG_DIR/config.toml" ]; then
    pass "Config file created at $CONFIG_DIR/config.toml"
else
    fail "Config file not created"
fi
rm -rf "$TMPDIR_INIT"
TMPDIR_INIT=""

# Test 7: Quiet flag and shorthand (-q) on the dry-run query surface
echo ""
echo "7. Quiet mode"
run_test_with_output "upp update -n --quiet" "smoke-tool" "$BINARY" update -n --quiet
run_test_with_output "upp update --dry-run -q" "smoke-tool" "$BINARY" update --dry-run -q

# Test 8: Verbose flag and shorthand (-v) on the dry-run query surface
echo ""
echo "8. Verbose mode"
run_test_with_output "upp update -n --verbose" "smoke-tool" "$BINARY" update -n --verbose
run_test_with_output "upp update --dry-run -v" "smoke-tool" "$BINARY" update --dry-run -v

# Test 9: Filter flags on the dry-run query surface
echo ""
echo "9. Filter flags"
run_test_with_output "upp update -n --only smoke-tool" "smoke-tool" "$BINARY" update -n --only smoke-tool
run_test_with_output "upp update -n --only npm (disabled warning)" "not found" "$BINARY" update -n --only npm
run_test_with_output "upp update -n --only brew (disabled warning)" "not found" "$BINARY" update -n --only brew
run_test_with_output "upp update -n --only pacman (disabled warning)" "not found" "$BINARY" update -n --only pacman
run_test_with_output "upp update -n --only uv (disabled warning)" "not found" "$BINARY" update -n --only uv

# Test 10: Dry-run flag and shorthand (-n)
echo ""
echo "10. Dry-run mode"
run_test_with_output "upp update --dry-run" "smoke-tool" "$BINARY" update --dry-run
run_test_with_output "upp update -n" "smoke-tool" "$BINARY" update -n

# Test 11: Pruned commands rejected with exit 1
echo ""
echo "11. Pruned commands error handling"
run_test_exit_code "upp export (pruned, exit 1)" 1 "$BINARY" export
run_test_exit_code "upp import (pruned, exit 1)" 1 "$BINARY" import "/tmp/nonexistent.toml"

# Test 12: Removed flags rejected (spec command-interface / bulk-update)
echo ""
echo "12. Removed flags rejected"
run_test_exit_code "upp update --manager apt (removed, exit 1)" 1 "$BINARY" update --manager apt
run_test_exit_code "upp update --update-group brew (removed, exit 1)" 1 "$BINARY" update --update-group brew
run_test_exit_code "upp update --skip apt (removed, exit 1)" 1 "$BINARY" update --skip apt

# Test 13: Doctor diagnostics and uninstall dry-run
# Doctor uses --no-network so smoke tests remain fully hermetic and make zero
# outbound HTTPS requests.
echo ""
echo "13. Doctor diagnostics & uninstall dry-run"
run_test_with_output "upp doctor --help" "diagnostics" "$BINARY" doctor --help
run_test "upp doctor --no-network" "$BINARY" doctor --no-network
run_test "upp doctor --no-network -q" "$BINARY" doctor --no-network -q
run_test_with_output "upp uninstall --dry-run" "Dry run" "$BINARY" uninstall --dry-run

# --- Summary ---

echo ""
echo "=============="
echo -e "Results: ${GREEN}$PASS passed${NC}, ${RED}$FAIL failed${NC}, $TOTAL total"

if [ "$FAIL" -gt 0 ]; then
    echo -e "${RED}Some tests failed.${NC}"
    exit 1
else
    echo -e "${GREEN}All tests passed!${NC}"
    exit 0
fi
