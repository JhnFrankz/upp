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

// splitShellSegments splits a shell command into segments on unquoted
// separators while preserving quotes and backslash escapes so downstream
// tokenizers can inspect both raw and unquoted forms. It also recursively
// extracts command substitutions (`...` and $(...)) outside single quotes
// (including inside double quotes) up to a bounded depth.
func splitShellSegments(cmd string) []shellSegment {
	return splitShellSegmentsDepth(cmd, 0)
}

func splitShellSegmentsDepth(cmd string, depth int) []shellSegment {
	if depth > 4 {
		return nil
	}
	var segs []shellSegment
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
	if depth < 4 && (strings.ContainsRune(cmd, '`') || strings.Contains(cmd, "$(")) {
		for _, sub := range extractCommandSubexprs(cmd) {
			segs = append(segs, splitShellSegmentsDepth(sub, depth+1)...)
		}
	}
	return segs
}

// extractCommandSubexprs collects command-substitution bodies inside unescaped
// backticks (`...`) and double-quoted $(...) outside single quotes (POSIX
// shells execute both inside double quotes).
func extractCommandSubexprs(cmd string) []string {
	var subs []string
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
					subs = append(subs, inner)
				}
				i = j
			}
			continue
		}
		if quote == '"' && ch == '$' && i+1 < len(cmd) && cmd[i+1] == '(' {
			start := i + 2
			j := start
			parenDepth := 1
			var innerQuote byte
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
					if c == '(' {
						parenDepth++
					} else if c == ')' {
						parenDepth--
						if parenDepth == 0 {
							break
						}
					}
				}
				j++
			}
			if parenDepth == 0 && j < len(cmd) {
				inner := strings.TrimSpace(cmd[start:j])
				if inner != "" {
					subs = append(subs, inner)
				}
				i = j
			}
		}
	}
	return subs
}

// skipCommandPrefixes advances past env assignments (KEY=val) and benign/common
// command wrappers (env, nice, nohup, timeout, command, exec, builtin, time,
// stdbuf) and returns the index of the effective command token plus any
// embedded payload strings (e.g. from `env -S "..."`).
func skipCommandPrefixes(tokens []string) (idx int, payloads []string) {
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if tok == "" || isEnvAssignment(tok) {
			i++
			continue
		}
		base := normalizedCmdBase(tok)
		switch base {
		case "env":
			i++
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
				case "-u", "--unset", "-C", "--chdir":
					i += 2
					continue
				case "-S", "--split-string":
					if i+1 < len(tokens) {
						payloads = append(payloads, tokens[i+1])
					}
					i += 2
					continue
				}
				if strings.HasPrefix(next, "--unset=") || strings.HasPrefix(next, "--chdir=") {
					i++
					continue
				}
				if strings.HasPrefix(next, "--split-string=") {
					payloads = append(payloads, strings.TrimPrefix(next, "--split-string="))
					i++
					continue
				}
				if strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "--") && len(next) > 1 {
					flags := next[1:]
					consumedNext := false
					for k := 0; k < len(flags); k++ {
						switch flags[k] {
						case 'S':
							if k < len(flags)-1 {
								payloads = append(payloads, flags[k+1:])
							} else {
								if i+1 < len(tokens) {
									payloads = append(payloads, tokens[i+1])
								}
								consumedNext = true
							}
							k = len(flags)
						case 'u', 'C':
							if k == len(flags)-1 {
								consumedNext = true
							}
							k = len(flags)
						}
					}
					if consumedNext {
						i += 2
					} else {
						i++
					}
					continue
				}
				if strings.HasPrefix(next, "-") {
					i++
					continue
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
					i += 2
					continue
				}
				if strings.HasPrefix(next, "-") {
					i++
					continue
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
				if next == "-s" || next == "--signal" || next == "-k" || next == "--kill-after" {
					i += 2
					continue
				}
				if strings.HasPrefix(next, "-") {
					i++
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
				if next == "-i" || next == "-o" || next == "-e" || next == "--input" || next == "--output" || next == "--error" {
					i += 2
					continue
				}
				if strings.HasPrefix(next, "-") {
					i++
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
				if next == "-p" || next == "-v" || next == "-V" {
					i++
					continue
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
					i += 2
					continue
				}
				if next == "-c" || next == "-l" {
					i++
					continue
				}
				if strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "--") && len(next) > 1 {
					flags := next[1:]
					valid := true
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
							valid = false
							k = len(flags)
						}
					}
					if valid {
						if consumedNext {
							i += 2
						} else {
							i++
						}
						continue
					}
				}
				break
			}
		case "nohup", "builtin":
			i++
			if i < len(tokens) && tokens[i] == "--" {
				i++
			}
		case "time":
			i++
			for i < len(tokens) && (tokens[i] == "-p" || tokens[i] == "--") {
				if tokens[i] == "--" {
					i++
					break
				}
				i++
			}
		default:
			return i, payloads
		}
	}
	return i, payloads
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

// stripUnixBackslashEscapes removes Unix backslash escapes before ASCII letters
// (e.g. `s\udo` -> `sudo`, `\rm` -> `rm`) while leaving Windows paths intact.
func stripUnixBackslashEscapes(tok string) string {
	if !strings.ContainsRune(tok, '\\') || strings.ContainsRune(tok, ':') {
		return tok
	}
	lower := strings.ToLower(tok)
	if strings.Count(tok, `\`) > 1 && (strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat")) {
		return tok
	}
	var b strings.Builder
	b.Grow(len(tok))
	for i := 0; i < len(tok); i++ {
		if tok[i] == '\\' && i+1 < len(tok) {
			next := tok[i+1]
			if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') {
				b.WriteByte(next)
				i++
				continue
			}
		}
		b.WriteByte(tok[i])
	}
	return b.String()
}

// hasObfuscatedSensitiveToken reports whether a raw segment token uses inline
// quoting or backslash escaping around/inside a sensitive command name
// (e.g. `s'u'do`, `\su`, `s\udo`, `r"m"`, `e'v'al`, `\sh`). Full-path Windows/Unix
// strings wrapped in outer quotes (e.g. `"C:\Program Files\Git\bin\bash.exe"`)
// are handled normally by pipe-to-shell/wrapper checks rather than flagged here
// unless the quotes split characters inside the token.
func hasObfuscatedSensitiveToken(rawSeg string) bool {
	// Walk whitespace-delimited raw tokens preserving quotes.
	var quote byte
	inTok := false
	start := 0
	check := func(rawTok string) bool {
		if !strings.ContainsAny(rawTok, `'"\`) {
			return false
		}
		// Ignore a Windows path with backslashes and no inline quotes around the base name.
		hasQuote := strings.ContainsAny(rawTok, `'"`)
		if !hasQuote && strings.ContainsRune(rawTok, '\\') {
			// Skip drive-qualified Windows paths and multi-segment Windows executables.
			if strings.ContainsRune(rawTok, ':') {
				return false
			}
			lower := strings.ToLower(rawTok)
			if strings.Count(rawTok, `\`) > 1 && (strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat")) {
				return false
			}
			unquoted := stripUnixBackslashEscapes(strings.Join(platform.TokenizeShellCommand(rawTok), ""))
			base := normalizedCmdBase(unquoted)
			return isPrivilegeEscalatorBase(base) || base == "eval" || isDestructiveCmdBase(base) || isShellInterpreterBase(base)
		}
		// Outer-quoted single string without interior quote splitting (e.g. `"C:\Program Files\...\bash.exe"`)
		if len(rawTok) >= 2 && ((rawTok[0] == '"' && rawTok[len(rawTok)-1] == '"') || (rawTok[0] == '\'' && rawTok[len(rawTok)-1] == '\'')) {
			inner := rawTok[1 : len(rawTok)-1]
			if !strings.ContainsAny(inner, `'"`) {
				return false
			}
		}
		unquoted := stripUnixBackslashEscapes(strings.Join(platform.TokenizeShellCommand(rawTok), ""))
		base := normalizedCmdBase(unquoted)
		return isPrivilegeEscalatorBase(base) || base == "eval" || isDestructiveCmdBase(base) || isShellInterpreterBase(base)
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

// isShellOrInterpreterExec reports whether tokens invoke a shell or scripting
// interpreter with an inline code-execution flag (e.g. `sh -c`, `cmd /c`,
// `powershell -c/-enc`, `python3 -c`, `node -e`), and returns any inline
// payload strings for recursive privilege scanning.
func isShellOrInterpreterExec(tokens []string, idx int) (bool, []string) {
	if idx >= len(tokens) {
		return false, nil
	}
	base := normalizedCmdBase(tokens[idx])
	args := tokens[idx+1:]
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "ash", "fish":
		for i, arg := range args {
			if arg == "--" {
				break
			}
			if arg == "-c" {
				if i+1 < len(args) {
					return true, []string{args[i+1]}
				}
				return true, nil
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1 {
				flags := arg[1:]
				if pos := strings.IndexByte(flags, 'c'); pos >= 0 {
					if pos < len(flags)-1 {
						return true, []string{flags[pos+1:]}
					}
					if i+1 < len(args) {
						return true, []string{args[i+1]}
					}
					return true, nil
				}
			}
		}
	case "cmd":
		for i, arg := range args {
			lower := strings.ToLower(arg)
			if lower == "/c" || lower == "/k" {
				if i+1 < len(args) {
					return true, []string{strings.Join(args[i+1:], " ")}
				}
				return true, nil
			}
			if strings.HasPrefix(lower, "/c") || strings.HasPrefix(lower, "/k") {
				rest := arg[2:]
				if i+1 < len(args) {
					rest = rest + " " + strings.Join(args[i+1:], " ")
				}
				return true, []string{strings.TrimSpace(rest)}
			}
		}
	case "powershell", "pwsh":
		for i, arg := range args {
			lower := strings.ToLower(arg)
			switch lower {
			case "-c", "-command", "--command", "/c", "/command", "-e", "-ec", "-enc", "-encodedcommand", "/e", "/enc", "/encodedcommand":
				if i+1 < len(args) {
					return true, []string{strings.Join(args[i+1:], " ")}
				}
				return true, nil
			}
		}
	default:
		if isScriptInterpreterBase(base) {
			for i, arg := range args {
				if arg == "--" {
					break
				}
				if arg == "-c" || arg == "-e" || arg == "--eval" {
					if i+1 < len(args) {
						return true, []string{args[i+1]}
					}
					return true, nil
				}
				if strings.HasPrefix(arg, "--eval=") {
					return true, []string{strings.TrimPrefix(arg, "--eval=")}
				}
				if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1 {
					flags := arg[1:]
					for k := 0; k < len(flags); k++ {
						if flags[k] == 'c' || flags[k] == 'e' {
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

// hasDestructiveTokenizedCommand inspects unquoted tokens for destructive Unix
// `rm` flag permutations and Windows `rmdir`/`rd`/`del`/`erase` invocations.
func hasDestructiveTokenizedCommand(tokens []string, idx int) bool {
	if idx >= len(tokens) {
		return false
	}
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

// extractInlinePrivileges scans tokenized command segments (including
// quote-split command names and inline shell/env payloads) for privilege
// escalators that raw regex/word checks miss.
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

	segs := splitShellSegments(cmd)
	for _, seg := range segs {
		idx, payloads := skipCommandPrefixes(seg.tokens)
		if idx < len(seg.tokens) {
			base := normalizedCmdBase(stripUnixBackslashEscapes(seg.tokens[idx]))
			if isPrivilegeEscalatorBase(base) {
				add(base)
			}
			if _, shellPayloads := isShellOrInterpreterExec(seg.tokens, idx); len(shellPayloads) > 0 {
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
