package security

import (
	"strings"

	"github.com/JhnFrankz/upp/internal/platform"
)

// shellSegment holds a raw shell statement slice (split on unquoted shell
// separators ;, &&, ||, |, |&, &, \n, (, ), {, }) and its tokenized args.
type shellSegment struct {
	raw    string
	tokens []string
}

type commandSubexpr struct {
	body       string
	isBacktick bool
}

// splitShellSegments splits a shell command into segments on unquoted
// separators while preserving quotes and backslash escapes so downstream
// tokenizers can inspect both raw and unquoted forms. It also recursively
// extracts command substitutions (`...` and double-quoted $(...)) outside
// single quotes up to a bounded depth.
func splitShellSegments(cmd string) []shellSegment {
	segs, _ := splitShellSegmentsDepth(cmd, 0)
	return segs
}

func splitShellSegmentsDepth(cmd string, depth int) (segs []shellSegment, suspicious bool) {
	if depth > 4 {
		return nil, true
	}
	var quote byte
	start := 0

	flush := func(end int) {
		raw := strings.TrimSpace(cmd[start:end])
		if raw == "" {
			return
		}
		tokens := platform.TokenizeShellCommand(raw)
		if len(tokens) > 0 {
			segs = append(segs, shellSegment{raw: raw, tokens: tokens})
		}
	}

	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			if quote == '"' && ch == '\\' && i+1 < len(cmd) {
				i++
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == '\\' && i+1 < len(cmd) {
			i++
			continue
		}
		switch ch {
		case ';', '\n', '(', ')', '{', '}':
			flush(i)
			start = i + 1
		case '&':
			// Keep fd duplications (2>&1, >&2, >&-, <&0) and &> redirects inside the segment.
			if i+1 < len(cmd) && cmd[i+1] == '&' {
				flush(i)
				i++
				start = i + 1
				continue
			}
			if i+1 < len(cmd) && cmd[i+1] == '>' {
				i++
				continue
			}
			if i > 0 && (cmd[i-1] == '>' || cmd[i-1] == '<' || cmd[i-1] == '|') {
				continue
			}
			flush(i)
			start = i + 1
		case '|':
			flush(i)
			if i+1 < len(cmd) && (cmd[i+1] == '|' || cmd[i+1] == '&') {
				i++
			}
			start = i + 1
		}
	}
	flush(len(cmd))
	if strings.ContainsRune(cmd, '`') || strings.Contains(cmd, "$(") {
		subs, subSuspicious := extractCommandSubexprs(cmd)
		if subSuspicious {
			suspicious = true
		}
		if len(subs) > 0 {
			if depth >= 4 {
				suspicious = true
			} else {
				for _, sub := range subs {
					body := sub.body
					if sub.isBacktick {
						body = unescapeBacktickLayer(body)
					}
					nestedSegs, nestedSuspicious := splitShellSegmentsDepth(body, depth+1)
					segs = append(segs, nestedSegs...)
					if nestedSuspicious {
						suspicious = true
					}
				}
			}
		}
	}
	return segs, suspicious
}

// unescapeBacktickLayer removes one POSIX backtick escaping layer (\$ -> $,
// \` -> `, \\ -> \) before recursively parsing a nested backtick body.
func unescapeBacktickLayer(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '$', '`', '\\':
				b.WriteByte(s[i+1])
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// extractCommandSubexprs collects command-substitution bodies inside unescaped
// backticks (`...`) and double-quoted $(...) outside single quotes (POSIX
// shells execute both inside double quotes). It tracks `case ... in ... esac`
// inside $(...) so pattern-closing `)` does not prematurely terminate the
// outer substitution, and returns suspicious=true on unclosed double-quoted
// substitutions so callers can fail closed.
func extractCommandSubexprs(cmd string) ([]commandSubexpr, bool) {
	var subs []commandSubexpr
	var suspicious bool
	var quote byte
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			}
			continue
		}
		if ch == '\\' && i+1 < len(cmd) {
			i++
			continue
		}
		if quote == 0 && ch == '\'' {
			quote = '\''
			continue
		}
		if ch == '"' {
			if quote == '"' {
				quote = 0
			} else {
				quote = '"'
			}
			continue
		}
		if ch == '`' {
			start := i + 1
			j := start
			for j < len(cmd) {
				if cmd[j] == '\\' && j+1 < len(cmd) {
					j += 2
					continue
				}
				if cmd[j] == '`' {
					break
				}
				j++
			}
			if j < len(cmd) {
				inner := strings.TrimSpace(cmd[start:j])
				if inner != "" {
					subs = append(subs, commandSubexpr{body: inner, isBacktick: true})
				}
				i = j
			} else if quote == '"' {
				suspicious = true
			}
			continue
		}
		if quote == '"' && ch == '$' && i+1 < len(cmd) && cmd[i+1] == '(' {
			start := i + 2
			j := start
			parenDepth := 1
			caseDepth := 0
			inCmdPos := true
			var word strings.Builder
			var innerQuote byte
			flushWord := func() {
				if word.Len() == 0 {
					return
				}
				w := word.String()
				word.Reset()
				switch {
				case inCmdPos && w == "case":
					caseDepth++
					inCmdPos = false
				case w == "esac":
					if caseDepth > 0 {
						caseDepth--
					}
					inCmdPos = true
				case w == "then" || w == "do" || w == "else" || w == "elif":
					inCmdPos = true
				default:
					inCmdPos = false
				}
			}
			for j < len(cmd) && parenDepth > 0 {
				c := cmd[j]
				if innerQuote == '\'' {
					if c == '\'' {
						innerQuote = 0
					}
					j++
					continue
				}
				if c == '\\' && j+1 < len(cmd) {
					j += 2
					continue
				}
				if innerQuote == 0 && c == '\'' {
					innerQuote = '\''
					j++
					continue
				}
				if c == '"' {
					if innerQuote == '"' {
						innerQuote = 0
					} else {
						innerQuote = '"'
					}
					j++
					continue
				}
				if innerQuote == 0 {
					if isWordByte(c) {
						word.WriteByte(c)
						j++
						continue
					}
					flushWord()
					switch c {
					case ';', '\n', '|', '&', '{', '}':
						inCmdPos = true
					case '(':
						parenDepth++
						inCmdPos = true
					case ')':
						// Inside a `case ... esac` block at the outer $(...) level,
						// `)` closes a pattern arm rather than the substitution.
						if caseDepth > 0 && parenDepth == 1 {
							inCmdPos = true
						} else {
							parenDepth--
							if parenDepth == 0 {
								goto doneSub
							}
							inCmdPos = false
						}
					}
				}
				j++
			}
		doneSub:
			if parenDepth == 0 && j < len(cmd) {
				inner := strings.TrimSpace(cmd[start:j])
				if inner != "" {
					subs = append(subs, commandSubexpr{body: inner})
				}
				i = j
			} else {
				suspicious = true
			}
		}
	}
	return subs, suspicious
}

type prefixParseResult struct {
	tokens     []string // effective normalized argv after prefix stripping & env -S reconstitution
	payloads   []string // embedded payload strings for recursive scanning
	suspicious bool     // fail-closed RiskHigh (unrecognized wrapper option, depth exceeded, etc.)
}

// isShellControlKeyword reports POSIX keywords that may precede a command
// without a separator (e.g. `! rm -rf /`, `if true; then su; fi`).
func isShellControlKeyword(tok string) bool {
	switch tok {
	case "!", "if", "then", "elif", "else", "do", "while", "until", "coproc":
		return true
	default:
		return false
	}
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// consumeLeadingRedirection consumes a standalone redirection operator + target
// (e.g. `2> /dev/null cmd`) or an attached redirection token (e.g. `2>/dev/null cmd`).
func consumeLeadingRedirection(tokens []string, i int) (int, bool) {
	if i >= len(tokens) {
		return i, false
	}
	tok := tokens[i]
	pos := 0
	for pos < len(tok) && tok[pos] >= '0' && tok[pos] <= '9' {
		pos++
	}
	rest := tok[pos:]
	var opLen int
	switch {
	case pos == 0 && strings.HasPrefix(rest, "&>>"):
		opLen = 3
	case pos == 0 && strings.HasPrefix(rest, "&>"):
		opLen = 2
	case strings.HasPrefix(rest, "<<-"):
		opLen = 3
	case strings.HasPrefix(rest, "<<<"):
		opLen = 3
	case strings.HasPrefix(rest, "<<"):
		opLen = 2
	case strings.HasPrefix(rest, ">>"):
		opLen = 2
	case strings.HasPrefix(rest, ">|"):
		opLen = 2
	case strings.HasPrefix(rest, "<>"):
		opLen = 2
	case strings.HasPrefix(rest, ">") || strings.HasPrefix(rest, "<"):
		opLen = 1
	default:
		return i, false
	}
	if len(rest) == opLen {
		if i+1 < len(tokens) {
			return i + 2, true
		}
		return i + 1, true
	}
	return i + 1, true
}

// parseCommandPrefix normalizes tokens, advances past env assignments, leading
// redirections, shell negation/keywords, and known wrappers (env, nice, nohup,
// timeout, command, exec, builtin, time, stdbuf), reconstitutes `env -S` split
// strings together with trailing argv, and fails closed (suspicious=true) on
// unrecognized wrapper options or pathological nesting.
func parseCommandPrefix(rawTokens []string) prefixParseResult {
	tokens := normalizeTokens(rawTokens)
	var payloads []string
	i := 0
	steps := 0

	reconstitute := func(splitStr string, afterIdx int) {
		payloads = append(payloads, splitStr)
		splitToks := normalizeTokens(platform.TokenizeShellCommand(splitStr))
		tail := tokens[afterIdx:]
		combined := make([]string, 0, len(splitToks)+len(tail))
		combined = append(combined, splitToks...)
		combined = append(combined, tail...)
		tokens = combined
		i = 0
	}

	for i < len(tokens) {
		steps++
		if steps > 32 {
			return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
		}
		tok := tokens[i]
		if tok == "" || isEnvAssignment(tok) || isShellControlKeyword(tok) {
			i++
			continue
		}
		if nextI, consumed := consumeLeadingRedirection(tokens, i); consumed {
			i = nextI
			continue
		}

		base := normalizedCmdBase(tok)
		switch base {
		case "env":
			i++
			reconstituted := false
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					break
				}
				if isEnvAssignment(next) {
					i++
					continue
				}
				switch next {
				case "-u", "--unset", "-C", "--chdir", "-a", "--argv0",
					"--env0-from", "--block-signal", "--default-signal", "--ignore-signal":
					if i+1 >= len(tokens) {
						return prefixParseResult{payloads: payloads, suspicious: true}
					}
					i += 2
					continue
				case "-i", "--ignore-environment", "-0", "--null", "-v", "--debug", "--list-signal-handling":
					i++
					continue
				case "-S", "--split-string":
					if i+1 >= len(tokens) {
						return prefixParseResult{payloads: payloads, suspicious: true}
					}
					reconstitute(tokens[i+1], i+2)
					reconstituted = true
				}
				if reconstituted {
					break
				}
				if strings.HasPrefix(next, "--unset=") ||
					strings.HasPrefix(next, "--chdir=") ||
					strings.HasPrefix(next, "--argv0=") ||
					strings.HasPrefix(next, "--env0-from=") ||
					strings.HasPrefix(next, "--block-signal=") ||
					strings.HasPrefix(next, "--default-signal=") ||
					strings.HasPrefix(next, "--ignore-signal=") {
					i++
					continue
				}
				if strings.HasPrefix(next, "--split-string=") {
					reconstitute(strings.TrimPrefix(next, "--split-string="), i+1)
					reconstituted = true
					break
				}
				if strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "--") && len(next) > 1 {
					flags := next[1:]
					consumedNext := false
					for k := 0; k < len(flags); k++ {
						switch flags[k] {
						case 'i', '0', 'v':
							continue
						case 'S':
							var splitStr string
							afterIdx := i + 1
							if k < len(flags)-1 {
								splitStr = flags[k+1:]
							} else {
								if i+1 >= len(tokens) {
									return prefixParseResult{payloads: payloads, suspicious: true}
								}
								splitStr = tokens[i+1]
								afterIdx = i + 2
							}
							reconstitute(splitStr, afterIdx)
							reconstituted = true
							k = len(flags)
						case 'u', 'C', 'a':
							if k == len(flags)-1 {
								consumedNext = true
							}
							k = len(flags)
						default:
							return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
						}
					}
					if reconstituted {
						break
					}
					if consumedNext {
						if i+1 >= len(tokens) {
							return prefixParseResult{payloads: payloads, suspicious: true}
						}
						i += 2
					} else {
						i++
					}
					continue
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				break
			}
		case "nice":
			i++
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					break
				}
				if next == "-n" || next == "--adjustment" {
					if i+1 >= len(tokens) {
						return prefixParseResult{payloads: payloads, suspicious: true}
					}
					i += 2
					continue
				}
				if strings.HasPrefix(next, "--adjustment=") {
					i++
					continue
				}
				if strings.HasPrefix(next, "-n") && len(next) > 2 {
					i++
					continue
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 && isASCIIDigits(next[1:]) {
					i++
					continue
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				break
			}
		case "timeout":
			i++
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					// Even after "--", the first positional argument to timeout is the duration.
					if i < len(tokens) {
						i++
					}
					break
				}
				switch next {
				case "-s", "--signal", "-k", "--kill-after":
					if i+1 >= len(tokens) {
						return prefixParseResult{payloads: payloads, suspicious: true}
					}
					i += 2
					continue
				case "--preserve-status", "--foreground", "--verbose":
					i++
					continue
				}
				if strings.HasPrefix(next, "--signal=") || strings.HasPrefix(next, "--kill-after=") {
					i++
					continue
				}
				if strings.HasPrefix(next, "--") {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					flags := next[1:]
					consumedNext := false
					for k := 0; k < len(flags); k++ {
						switch flags[k] {
						case 'f', 'v':
							continue
						case 's', 'k':
							if k == len(flags)-1 {
								consumedNext = true
							}
							k = len(flags)
						default:
							return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
						}
					}
					if consumedNext {
						if i+1 >= len(tokens) {
							return prefixParseResult{payloads: payloads, suspicious: true}
						}
						i += 2
					} else {
						i++
					}
					continue
				}
				// First positional argument to timeout is the duration.
				i++
				break
			}
		case "stdbuf":
			i++
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					break
				}
				switch next {
				case "-i", "-o", "-e", "--input", "--output", "--error":
					if i+1 >= len(tokens) {
						return prefixParseResult{payloads: payloads, suspicious: true}
					}
					i += 2
					continue
				}
				if strings.HasPrefix(next, "--input=") ||
					strings.HasPrefix(next, "--output=") ||
					strings.HasPrefix(next, "--error=") {
					i++
					continue
				}
				if strings.HasPrefix(next, "--") {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					flags := next[1:]
					consumedNext := false
					for k := 0; k < len(flags); k++ {
						switch flags[k] {
						case 'i', 'o', 'e':
							if k == len(flags)-1 {
								consumedNext = true
							}
							k = len(flags)
						default:
							return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
						}
					}
					if consumedNext {
						if i+1 >= len(tokens) {
							return prefixParseResult{payloads: payloads, suspicious: true}
						}
						i += 2
					} else {
						i++
					}
					continue
				}
				break
			}
		case "command":
			i++
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					break
				}
				if strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "--") && len(next) > 1 {
					for k := 1; k < len(next); k++ {
						switch next[k] {
						case 'p', 'v', 'V':
						default:
							return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
						}
					}
					i++
					continue
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				break
			}
		case "exec":
			i++
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					break
				}
				if next == "-a" {
					if i+1 >= len(tokens) {
						return prefixParseResult{payloads: payloads, suspicious: true}
					}
					i += 2
					continue
				}
				if strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "--") && len(next) > 1 {
					flags := next[1:]
					consumedNext := false
					for k := 0; k < len(flags); k++ {
						switch flags[k] {
						case 'c', 'l':
							continue
						case 'a':
							if k == len(flags)-1 {
								consumedNext = true
							}
							k = len(flags)
						default:
							return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
						}
					}
					if consumedNext {
						if i+1 >= len(tokens) {
							return prefixParseResult{payloads: payloads, suspicious: true}
						}
						i += 2
					} else {
						i++
					}
					continue
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				break
			}
		case "nohup", "builtin":
			i++
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					break
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				break
			}
		case "time":
			i++
			for i < len(tokens) {
				next := tokens[i]
				if next == "--" {
					i++
					break
				}
				switch next {
				case "-p", "-v", "--portability", "--verbose", "-a", "--append", "-q", "--quiet":
					i++
					continue
				case "-f", "--format", "-o", "--output":
					if i+1 >= len(tokens) {
						return prefixParseResult{payloads: payloads, suspicious: true}
					}
					i += 2
					continue
				}
				if strings.HasPrefix(next, "--format=") || strings.HasPrefix(next, "--output=") {
					i++
					continue
				}
				if strings.HasPrefix(next, "-") && len(next) > 1 {
					return prefixParseResult{tokens: tokens[i:], payloads: payloads, suspicious: true}
				}
				break
			}
		default:
			return prefixParseResult{tokens: tokens[i:], payloads: payloads}
		}
	}
	return prefixParseResult{tokens: nil, payloads: payloads}
}

func isCommandWrapperBase(base string) bool {
	switch base {
	case "env", "nice", "timeout", "stdbuf", "command", "exec", "nohup", "builtin", "time":
		return true
	default:
		return false
	}
}

func isSensitiveBase(base string) bool {
	return isPrivilegeEscalatorBase(base) || base == "eval" || isDestructiveCmdBase(base) || isShellInterpreterBase(base) || isCommandWrapperBase(base)
}

func normalizedCmdBase(tok string) string {
	tok = strings.Trim(tok, `"'`)
	if idx := strings.LastIndexAny(tok, `/\`); idx >= 0 {
		tok = tok[idx+1:]
	}
	base := strings.ToLower(tok)
	return strings.TrimSuffix(base, ".exe")
}

// isShellInterpreterBase reports whether base is a Unix/Windows shell or
// scripting interpreter (including versioned forms like python3.12, ruby3.3).
func isShellInterpreterBase(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "fish", "dash", "ksh", "ash", "powershell", "pwsh", "cmd", "xargs":
		return true
	case "python", "python2", "python3", "node", "ruby", "perl":
		return true
	}
	for _, prefix := range []string{"python", "ruby", "perl", "node"} {
		if strings.HasPrefix(base, prefix) && len(base) > len(prefix) {
			rest := base[len(prefix):]
			if isVersionSuffix(rest) {
				return true
			}
		}
	}
	return false
}

func isVersionSuffix(s string) bool {
	hasDigit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
			continue
		}
		if c == '.' && hasDigit {
			continue
		}
		return false
	}
	return hasDigit
}

func isPrivilegeEscalatorBase(base string) bool {
	switch base {
	case "sudo", "gsudo", "doas", "pkexec", "su", "runas":
		return true
	default:
		return false
	}
}

func isDestructiveCmdBase(base string) bool {
	switch base {
	case "rm", "rmdir", "rd", "del", "erase":
		return true
	default:
		return false
	}
}

func isWindowsPathToken(tok string) bool {
	if strings.ContainsRune(tok, ':') || strings.HasPrefix(tok, `\\`) {
		return true
	}
	lower := strings.ToLower(tok)
	if strings.Count(tok, `\`) > 1 &&
		(strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".cmd") ||
			strings.HasSuffix(lower, ".bat") || strings.HasSuffix(lower, ".ps1")) {
		return true
	}
	return false
}

// stripUnixBackslashEscapes removes Unix backslash escapes before any
// non-newline byte (e.g. `s\udo` -> `sudo`, `\-c` -> `-c`, `python\3` ->
// `python3`, `e\nv` -> `env`) while leaving Windows paths intact.
func stripUnixBackslashEscapes(tok string) string {
	if !strings.ContainsRune(tok, '\\') || isWindowsPathToken(tok) {
		return tok
	}
	var b strings.Builder
	b.Grow(len(tok))
	for i := 0; i < len(tok); i++ {
		if tok[i] == '\\' && i+1 < len(tok) && tok[i+1] != '\n' {
			b.WriteByte(tok[i+1])
			i++
			continue
		}
		b.WriteByte(tok[i])
	}
	return b.String()
}

func normalizeTokens(tokens []string) []string {
	if len(tokens) == 0 {
		return nil
	}
	out := make([]string, len(tokens))
	for i, tok := range tokens {
		out[i] = stripUnixBackslashEscapes(tok)
	}
	return out
}

// hasObfuscatedSensitiveToken reports whether a raw segment token uses inline
// quoting or backslash escaping around/inside a sensitive command name or flag
// (e.g. `s'u'do`, `\su`, `s\udo`, `e\nv`, `python\3`, `\-c`, `\-rf`, `r"m"`,
// `e'v'al`, `\sh`). Full-path Windows/Unix strings wrapped in outer quotes
// (e.g. `"C:\Program Files\Git\bin\bash.exe"`) are handled normally by
// pipe-to-shell/wrapper checks unless they contain backslash-obfuscated
// sensitive names or interior quote splitting.
func hasObfuscatedSensitiveToken(rawSeg string) bool {
	var quote byte
	inTok := false
	start := 0
	check := func(rawTok string) bool {
		if !strings.ContainsAny(rawTok, `'"\`) {
			return false
		}
		hasQuote := strings.ContainsAny(rawTok, `'"`)
		if !hasQuote && strings.ContainsRune(rawTok, '\\') {
			if isWindowsPathToken(rawTok) {
				return false
			}
			// Backslash-escaped flags (e.g. `\-c`, `\-rf`, `\-S`) are always obfuscation.
			if strings.Contains(rawTok, `\-`) && strings.HasPrefix(stripUnixBackslashEscapes(rawTok), "-") {
				return true
			}
			unquoted := stripUnixBackslashEscapes(strings.Join(platform.TokenizeShellCommand(rawTok), ""))
			base := normalizedCmdBase(unquoted)
			return isSensitiveBase(base)
		}
		// Outer-quoted single string without interior quote splitting.
		if len(rawTok) >= 2 && ((rawTok[0] == '"' && rawTok[len(rawTok)-1] == '"') || (rawTok[0] == '\'' && rawTok[len(rawTok)-1] == '\'')) {
			inner := rawTok[1 : len(rawTok)-1]
			if !strings.ContainsAny(inner, `'"`) {
				if rawTok[0] == '"' && strings.ContainsRune(inner, '\\') && !isWindowsPathToken(inner) {
					unquoted := stripUnixBackslashEscapes(inner)
					return isSensitiveBase(normalizedCmdBase(unquoted))
				}
				return false
			}
		}
		unquoted := stripUnixBackslashEscapes(strings.Join(platform.TokenizeShellCommand(rawTok), ""))
		base := normalizedCmdBase(unquoted)
		return isSensitiveBase(base)
	}

	for i := 0; i < len(rawSeg); i++ {
		ch := rawSeg[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else if quote == '"' && ch == '\\' && i+1 < len(rawSeg) {
				i++
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			if !inTok {
				start = i
				inTok = true
			}
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' {
			if inTok {
				if check(rawSeg[start:i]) {
					return true
				}
				inTok = false
			}
			continue
		}
		if !inTok {
			start = i
			inTok = true
		}
	}
	if inTok {
		return check(rawSeg[start:])
	}
	return false
}

func isAttachedShellPayload(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return true
		}
	}
	return false
}

// extractCmdInlineSwitch detects Windows cmd.exe /c or /k switches, including
// concatenated switch chains such as `/d/c`, `/q/c`, `/v:on/c`, and attached
// payloads such as `/c"rmdir /s /q C:\important"`.
func extractCmdInlineSwitch(arg string) (bool, string) {
	pos := 0
	for pos < len(arg) && arg[pos] == '/' {
		if pos+1 >= len(arg) {
			return false, ""
		}
		sw := arg[pos+1]
		if sw >= 'A' && sw <= 'Z' {
			sw += 'a' - 'A'
		}
		if sw == 'c' || sw == 'k' {
			return true, arg[pos+2:]
		}
		switch sw {
		case 'd', 'q', 'a', 'u', 's':
			pos += 2
		case 'v', 'e', 't':
			pos += 2
			if pos < len(arg) && arg[pos] == ':' {
				pos++
				for pos < len(arg) && arg[pos] != '/' {
					pos++
				}
			}
		default:
			return false, ""
		}
	}
	return false, ""
}

func matchPowerShellInlineFlag(arg string) (matched bool, inlineVal string) {
	if len(arg) < 2 || (arg[0] != '-' && arg[0] != '/') {
		return false, ""
	}
	trimmed := arg[1:]
	if strings.HasPrefix(arg, "--") {
		trimmed = arg[2:]
	}
	flagName := trimmed
	if sep := strings.IndexAny(trimmed, ":="); sep >= 0 {
		flagName = trimmed[:sep]
		inlineVal = trimmed[sep+1:]
	}
	lower := strings.ToLower(flagName)
	if lower == "" {
		return false, ""
	}
	if lower == "ec" || strings.HasPrefix("command", lower) || strings.HasPrefix("encodedcommand", lower) {
		return true, inlineVal
	}
	return false, ""
}

// isShellOrInterpreterExec reports whether normalized tokens invoke a shell or
// scripting interpreter with an inline code-execution flag (e.g. `sh -c`,
// `fish --command`, `cmd /d/c`, `powershell -co/-enc/-Command:...`,
// `python3 -c`, `node -e/-p`, `perl -e/-E`), and returns any inline payload
// strings for recursive privilege scanning.
func isShellOrInterpreterExec(tokens []string, idx int) (bool, []string) {
	if idx >= len(tokens) {
		return false, nil
	}
	tokens = normalizeTokens(tokens)
	base := normalizedCmdBase(tokens[idx])
	args := tokens[idx+1:]
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "ash":
		sawC := false
		var attachedPayload string
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				if sawC && i+1 < len(args) {
					return true, []string{args[i+1]}
				}
				break
			}
			if arg == "-o" || arg == "+o" {
				i++
				continue
			}
			if strings.HasPrefix(arg, "--") {
				continue
			}
			if strings.HasPrefix(arg, "-") && len(arg) > 1 {
				flags := arg[1:]
				if pos := strings.IndexByte(flags, 'c'); pos >= 0 {
					sawC = true
					if pos < len(flags)-1 && isAttachedShellPayload(flags[pos+1:]) {
						attachedPayload = flags[pos+1:]
					}
				}
				continue
			}
			if sawC {
				if attachedPayload != "" {
					return true, []string{attachedPayload, arg}
				}
				return true, []string{arg}
			}
			break
		}
		if sawC {
			if attachedPayload != "" {
				return true, []string{attachedPayload}
			}
			return true, nil
		}
	case "fish":
		sawC := false
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				if sawC && i+1 < len(args) {
					return true, []string{args[i+1]}
				}
				break
			}
			if arg == "--command" || arg == "-c" {
				if i+1 < len(args) {
					return true, []string{args[i+1]}
				}
				return true, nil
			}
			if strings.HasPrefix(arg, "--command=") {
				return true, []string{strings.TrimPrefix(arg, "--command=")}
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1 {
				flags := arg[1:]
				if pos := strings.IndexByte(flags, 'c'); pos >= 0 {
					sawC = true
					if pos < len(flags)-1 && isAttachedShellPayload(flags[pos+1:]) {
						return true, []string{flags[pos+1:]}
					}
				}
				continue
			}
			if sawC {
				return true, []string{arg}
			}
			break
		}
		if sawC {
			return true, nil
		}
	case "cmd":
		for i, arg := range args {
			if matched, rest := extractCmdInlineSwitch(arg); matched {
				if i+1 < len(args) {
					if rest != "" {
						rest = rest + " " + strings.Join(args[i+1:], " ")
					} else {
						rest = strings.Join(args[i+1:], " ")
					}
				}
				rest = strings.TrimSpace(rest)
				if rest != "" {
					return true, []string{rest}
				}
				return true, nil
			}
		}
	case "powershell", "pwsh":
		for i, arg := range args {
			if matched, inlineVal := matchPowerShellInlineFlag(arg); matched {
				rest := inlineVal
				if i+1 < len(args) {
					if rest != "" {
						rest = rest + " " + strings.Join(args[i+1:], " ")
					} else {
						rest = strings.Join(args[i+1:], " ")
					}
				}
				rest = strings.TrimSpace(rest)
				if rest != "" {
					return true, []string{rest}
				}
				return true, nil
			}
		}
	default:
		if isScriptInterpreterBase(base) {
			isNode := base == "node" || strings.HasPrefix(base, "node")
			isPerl := base == "perl" || strings.HasPrefix(base, "perl")
			for i, arg := range args {
				if arg == "--" {
					break
				}
				if arg == "-c" || arg == "-e" || arg == "--eval" ||
					(isNode && (arg == "-p" || arg == "--print")) ||
					(isPerl && arg == "-E") {
					if i+1 < len(args) {
						return true, []string{args[i+1]}
					}
					return true, nil
				}
				if strings.HasPrefix(arg, "--eval=") {
					return true, []string{strings.TrimPrefix(arg, "--eval=")}
				}
				if isNode && strings.HasPrefix(arg, "--print=") {
					return true, []string{strings.TrimPrefix(arg, "--print=")}
				}
				if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1 {
					flags := arg[1:]
					for k := 0; k < len(flags); k++ {
						ch := flags[k]
						if ch == 'c' || ch == 'e' || (isNode && ch == 'p') || (isPerl && ch == 'E') {
							if k < len(flags)-1 {
								return true, []string{flags[k+1:]}
							}
							if i+1 < len(args) {
								return true, []string{args[i+1]}
							}
							return true, nil
						}
					}
				}
			}
		}
	}
	return false, nil
}

func isScriptInterpreterBase(base string) bool {
	if base == "python" || base == "python2" || base == "python3" || base == "node" || base == "ruby" || base == "perl" {
		return true
	}
	for _, prefix := range []string{"python", "ruby", "perl", "node"} {
		if strings.HasPrefix(base, prefix) && len(base) > len(prefix) && isVersionSuffix(base[len(prefix):]) {
			return true
		}
	}
	return false
}

// hasDestructiveTokenizedCommand inspects normalized tokens for destructive
// Unix `rm` flag permutations and Windows `rmdir`/`rd`/`del`/`erase` invocations.
func hasDestructiveTokenizedCommand(tokens []string, idx int) bool {
	if idx >= len(tokens) {
		return false
	}
	tokens = normalizeTokens(tokens)
	base := normalizedCmdBase(tokens[idx])
	args := tokens[idx+1:]
	switch base {
	case "rm":
		var recursive, force, targetsAbs, afterDashDash bool
		for _, arg := range args {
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
			if strings.HasPrefix(arg, "/") {
				targetsAbs = true
			}
		}
		return recursive && (force || targetsAbs)
	case "rmdir", "rd":
		for _, arg := range args {
			lower := strings.ToLower(arg)
			if strings.HasPrefix(lower, "/") && strings.ContainsRune(lower[1:], 's') {
				return true
			}
		}
	case "del", "erase":
		for _, arg := range args {
			lower := strings.ToLower(arg)
			if strings.HasPrefix(lower, "/") && (strings.ContainsRune(lower[1:], 's') || strings.ContainsRune(lower[1:], 'f')) {
				return true
			}
		}
	}
	return false
}

// extractInlinePrivileges scans normalized command segments (including
// quote-split names, wrapper prefixes, env -S reconstitutions, and inline
// shell/interpreter payloads) for privilege escalators.
func extractInlinePrivileges(cmd string, depth int) []string {
	if depth > 4 || cmd == "" {
		return nil
	}
	var privs []string
	seen := make(map[string]bool)
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			privs = append(privs, p)
		}
	}

	segs, _ := splitShellSegmentsDepth(cmd, 0)
	for _, seg := range segs {
		res := parseCommandPrefix(seg.tokens)
		payloads := res.payloads
		if len(res.tokens) > 0 {
			base := normalizedCmdBase(res.tokens[0])
			if isPrivilegeEscalatorBase(base) {
				add(base)
			}
			if _, shellPayloads := isShellOrInterpreterExec(res.tokens, 0); len(shellPayloads) > 0 {
				payloads = append(payloads, shellPayloads...)
			}
		}
		for _, payload := range payloads {
			for _, p := range extractInlinePrivileges(payload, depth+1) {
				add(p)
			}
		}
	}
	return privs
}
