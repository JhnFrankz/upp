// Package security implements trust levels, risk classification, and
// confirmation prompts for tool execution safety.
package security

import (
	"regexp"
	"strings"
	"sync"

	"github.com/JhnFrankz/upp/internal/platform"
)

// TrustLevel represents how much the system trusts a tool adapter.
type TrustLevel int

const (
	// TrustCustomUntrusted is for custom adapters, untrusted by default.
	// It is the ZERO value on purpose: an unset TrustLevel MUST resolve to the
	// least-privileged level so unset trust fails closed. The zero value MUST
	// stay the least-privileged tier — never insert a new level before it.
	TrustCustomUntrusted TrustLevel = 0
	// TrustCustomTrusted is for custom adapters marked trusted=true in config.
	// It must never alias TrustOfficial: trust level MUST NOT bypass the risk matrix.
	TrustCustomTrusted TrustLevel = 1
	// TrustOfficial is for official, built-in adapters.
	TrustOfficial TrustLevel = 2
)

// String returns a human-readable trust label.
func (t TrustLevel) String() string {
	switch t {
	case TrustOfficial:
		return "official"
	case TrustCustomTrusted:
		return "custom-trusted"
	case TrustCustomUntrusted:
		return "custom-untrusted"
	default:
		return "unknown"
	}
}

// RiskLevel classifies how dangerous a command is.
type RiskLevel int

const (
	// RiskHigh is the ZERO value on purpose: an unset RiskLevel MUST resolve to
	// the most restrictive member so unclassified risk fails closed. The zero
	// value MUST stay the most restrictive tier — never insert a tier before it.
	RiskHigh RiskLevel = 0
	// RiskMedium may modify system state.
	RiskMedium RiskLevel = 1
	// RiskLow is non-destructive, no privileges required.
	RiskLow RiskLevel = 2
)

// String returns a human-readable risk label.
func (r RiskLevel) String() string {
	switch r {
	case RiskLow:
		return "LOW"
	case RiskMedium:
		return "MEDIUM"
	case RiskHigh:
		return "HIGH"
	default:
		return "UNKNOWN"
	}
}

// HighRiskKeywords are substrings that immediately classify a command as high risk.
var HighRiskKeywords = []string{
	"curl -fsSL",
}

// MediumRiskKeywords are substrings that classify a command as medium risk.
var MediumRiskKeywords = []string{
	"apt remove",
	"brew uninstall",
	"npm uninstall -g",
	"pnpm uninstall -g",
	"pip uninstall",
	"apt purge",
}

var (
	highRiskKeywordsLower   []string
	mediumRiskKeywordsLower []string
)

func init() {
	syncRiskKeywordsLower()
}

func syncRiskKeywordsLower() {
	highRiskKeywordsLower = make([]string, len(HighRiskKeywords))
	for i, kw := range HighRiskKeywords {
		highRiskKeywordsLower[i] = strings.ToLower(kw)
	}
	mediumRiskKeywordsLower = make([]string, len(MediumRiskKeywords))
	for i, kw := range MediumRiskKeywords {
		mediumRiskKeywordsLower[i] = strings.ToLower(kw)
	}
}

// ClassifyCommand uses a hybrid approach to determine the risk level of a command.
// It checks keyword matching first, then pattern matching for chaining/piping.
func ClassifyCommand(cmd string) RiskLevel {
	if containsWordFold(cmd, "eval") {
		return RiskHigh
	}
	if len(DetectPrivileges(cmd)) > 0 {
		return RiskHigh
	}

	// 1. Keyword matching — high risk first (short-circuits).
	for _, kw := range highRiskKeywordsLower {
		if platform.ContainsFold(cmd, kw) {
			return RiskHigh
		}
	}

	// 2. Pattern matching — pipe to shell, process substitution, or destructive
	// rm flag permutations are always high risk. Evaluated before medium-risk
	// keywords so compound commands with medium-risk verbs that pipe into a
	// shell or run destructive rm correctly evaluate to RiskHigh.
	if hasPipeToShell(cmd) || hasProcessSubstitution(cmd) || hasDestructiveRm(cmd) {
		return RiskHigh
	}

	// 3. Keyword matching — medium risk.
	for _, kw := range mediumRiskKeywordsLower {
		if platform.ContainsFold(cmd, kw) {
			return RiskMedium
		}
	}

	// 4. Pattern matching — command chaining or file output redirection increases risk.
	if hasCommandChaining(cmd) || hasOutputRedirection(cmd) {
		return RiskMedium
	}

	return RiskLow
}

// CheckNeedsConsent reports whether an adapter's declared check command is
// dangerous enough to require consent before it runs. A tool that declares no
// check command, or one classified RiskLow, needs no consent.
//
// A check command is arbitrary shell, so it is classified by its real risk
// exactly like an update command — never by the tool's trust level alone
// (spec security-model: custom check-command gate).
func CheckNeedsConsent(checkCmd string) bool {
	return checkCmd != "" && ClassifyCommand(checkCmd) != RiskLow
}

// hasProcessSubstitution detects bash/zsh process substitution (<(...) or >(...)).
func hasProcessSubstitution(cmd string) bool {
	return strings.Contains(cmd, "<(") || strings.Contains(cmd, ">(")
}

// hasDestructiveRm detects destructive rm invocations across flag permutations
// (e.g. rm -fr, rm -r -f, rm --recursive --force, rm -R /) without matching
// benign identifiers that merely contain "rm" (e.g. terraform -rf, rmtool -fr).
func hasDestructiveRm(cmd string) bool {
	if !containsWordFold(cmd, "rm") {
		return false
	}
	segments := strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ';' || r == '&' || r == '|' || r == '\n' || r == '(' || r == ')'
	})
	for _, seg := range segments {
		fields := strings.Fields(seg)
		i := 0
		for i < len(fields) {
			tok := fields[i]
			if isEnvAssignment(tok) {
				i++
				continue
			}
			base := commandBaseName(tok)
			if base == "command" || base == "exec" || base == "builtin" || base == "env" {
				i++
				continue
			}
			break
		}
		if i >= len(fields) || commandBaseName(fields[i]) != "rm" {
			continue
		}
		var recursive, force, targetsAbs, afterDashDash bool
		for _, arg := range fields[i+1:] {
			if !afterDashDash && arg == "--" {
				afterDashDash = true
				continue
			}
			if !afterDashDash && strings.HasPrefix(arg, "--") {
				switch arg {
				case "--recursive":
					recursive = true
				case "--force":
					force = true
				}
				continue
			}
			if !afterDashDash && strings.HasPrefix(arg, "-") && len(arg) > 1 {
				for _, ch := range arg[1:] {
					switch ch {
					case 'r', 'R':
						recursive = true
					case 'f':
						force = true
					}
				}
				continue
			}
			unquoted := strings.Trim(arg, `"'`)
			if strings.HasPrefix(unquoted, "/") {
				targetsAbs = true
			}
		}
		if recursive && (force || targetsAbs) {
			return true
		}
	}
	return false
}

func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func commandBaseName(tok string) string {
	tok = strings.Trim(tok, `"'`)
	if idx := strings.LastIndexAny(tok, `/\`); idx >= 0 {
		tok = tok[idx+1:]
	}
	return strings.ToLower(tok)
}

// hasOutputRedirection detects shell output redirection (> or >>) targeting a
// file while ignoring benign fd duplications (2>&1, >&2, >&-) and /dev/null sinks.
func hasOutputRedirection(cmd string) bool {
	if !strings.ContainsRune(cmd, '>') {
		return false
	}
	n := len(cmd)
	for i := 0; i < n; i++ {
		if cmd[i] == '\\' {
			i++
			continue
		}
		if cmd[i] != '>' {
			continue
		}
		// Skip process substitution >( already classified as RiskHigh.
		if i+1 < n && cmd[i+1] == '(' {
			continue
		}
		j := i + 1
		if j < n && cmd[j] == '>' {
			j++
		}
		for j < n && (cmd[j] == ' ' || cmd[j] == '\t') {
			j++
		}
		// Ignore fd duplications such as 2>&1, 1>&2, >&2, >&-.
		if j < n && cmd[j] == '&' {
			k := j + 1
			if k < n && cmd[k] == '-' {
				i = k
				continue
			}
			digits := 0
			for k < n && cmd[k] >= '0' && cmd[k] <= '9' {
				k++
				digits++
			}
			if digits > 0 {
				i = k - 1
				continue
			}
		}
		start := j
		for j < n {
			c := cmd[j]
			if c == ' ' || c == '\t' || c == ';' || c == '&' || c == '|' || c == '\n' || c == '<' || c == '>' || c == '(' || c == ')' {
				break
			}
			j++
		}
		target := strings.Trim(cmd[start:j], `"'`)
		if target == "/dev/null" {
			i = j - 1
			continue
		}
		return true
	}
	return false
}

// hasCommandChaining detects command chaining operators and generic shell pipelines.
func hasCommandChaining(cmd string) bool {
	if !strings.ContainsAny(cmd, "&|;$`\n") {
		return false
	}
	return strings.ContainsRune(cmd, '\n') ||
		strings.Contains(cmd, "&&") ||
		strings.Contains(cmd, "||") ||
		strings.Contains(cmd, ";") ||
		strings.Contains(cmd, "$(") ||
		hasPipe(cmd) ||
		hasSingleAmpersand(cmd) ||
		(strings.Contains(cmd, "`") && strings.Count(cmd, "`") >= 2)
}

// hasSingleAmpersand detects background command execution (&) while ignoring
// &&, |&, >&, &>, and <& redirections.
func hasSingleAmpersand(cmd string) bool {
	n := len(cmd)
	for i := 0; i < n; i++ {
		if cmd[i] != '&' {
			continue
		}
		if i+1 < n && (cmd[i+1] == '&' || cmd[i+1] == '>') {
			i++
			continue
		}
		if i > 0 && (cmd[i-1] == '>' || cmd[i-1] == '<' || cmd[i-1] == '|') {
			continue
		}
		return true
	}
	return false
}

// hasPipe detects whether a command contains a pipe operator (|),
// ignoring the logical OR operator (||).
func hasPipe(cmd string) bool {
	n := len(cmd)
	for i := 0; i < n; i++ {
		if cmd[i] != '|' {
			continue
		}
		if i+1 < n && cmd[i+1] == '|' {
			i++
			continue
		}
		return true
	}
	return false
}

var (
	rePipeShellOnce sync.Once
	rePipeShellVal  *regexp.Regexp
)

func getRePipeShell() *regexp.Regexp {
	rePipeShellOnce.Do(func() {
		rePipeShellVal = regexp.MustCompile(
			`(?i)^(?:\s*(?:sudo|gsudo|doas|pkexec)\s+)?` +
				`(?:\s*['"]?(?:[\w.:/\\ -]+[/\\])?env(?:\.exe)?['"]?(?:\s+-\S+)*\s+)?` +
				`(?:[A-Za-z_]\w*=(?:"[^"]*"|'[^']*'|\S*)\s+)*` +
				`(?:(?:command|exec|builtin)\s+)*` +
				`\\?['"]?(?:[\w.:/\\ -]+[/\\])?` +
				`(?:sh|bash|zsh|fish|dash|ksh|ash|powershell|pwsh|cmd|python3|python|node|ruby|perl|xargs)` +
				`(?:\.exe)?['"]?(?:$|[\s;&|<>'"])`,
		)
	})
	return rePipeShellVal
}

// hasPipeToShell detects piping output to a shell or script interpreter,
// ensuring token/word boundaries after the interpreter name to avoid false
// positives on tools sharing prefixes (sha256sum, node_exporter), and handling
// multi-space pipes, path-qualified shells (/bin/sh, /usr/bin/env bash), execution
// targets like xargs, and shells like dash, ksh, ash, and cmd.
func hasPipeToShell(cmd string) bool {
	if !strings.ContainsRune(cmd, '|') {
		return false
	}
	n := len(cmd)
	for i := 0; i < n; i++ {
		if cmd[i] != '|' {
			continue
		}

		// Skip logical OR (||)
		if i+1 < n && cmd[i+1] == '|' {
			i++
			continue
		}

		start := i + 1
		// Skip bash |& (pipe stderr)
		if start < n && cmd[start] == '&' {
			start++
		}

		right := strings.TrimLeft(cmd[start:], " \t")
		if getRePipeShell().MatchString(right) {
			return true
		}
	}
	return false
}
