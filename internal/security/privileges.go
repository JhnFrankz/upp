package security

import (
	"regexp"
	"strings"
	"sync"

	"github.com/JhnFrankz/upp/internal/platform"
)

var (
	reSuOnce    sync.Once
	reSuVal     *regexp.Regexp
	reRunasOnce sync.Once
	reRunasVal  *regexp.Regexp
	reAdminOnce sync.Once
	reAdminVal  *regexp.Regexp
)

func getReSu() *regexp.Regexp {
	reSuOnce.Do(func() {
		reSuVal = regexp.MustCompile(
			`(?i)(?:^|[;&|(\n` + "`" + `])\s*` +
				`(?:(?:sudo|gsudo|doas|pkexec|command|exec|builtin)\s+|env\s+(?:-\S+\s+)*|[A-Za-z_]\w*=(?:"[^"]*"|'[^']*'|\S*)\s+)*` +
				`(?:[\w./-]+/)?su(?:$|\s|[;&|)\n` + "`" + `])`,
		)
	})
	return reSuVal
}

func getReRunas() *regexp.Regexp {
	reRunasOnce.Do(func() {
		reRunasVal = regexp.MustCompile(`(?i)\brunas(\b|admin)`)
	})
	return reRunasVal
}

func getReAdmin() *regexp.Regexp {
	reAdminOnce.Do(func() {
		reAdminVal = regexp.MustCompile(`(?i)(?:runasadmin(?:istrator)?|/user:admin(?:istrator)?|(?:^|[\s;|&(\n` + "`" + `-])admin(?:istrator)?(?:$|[\s;|&)\n` + "`" + `-]))`)
	})
	return reAdminVal
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// containsWordFold reports whether s contains word (ASCII) as a standalone word
// token bounded by non-[A-Za-z0-9_] bytes, matching (?i)\b<word>\b without
// allocating or compiling a regexp.
func containsWordFold(s, word string) bool {
	if len(word) == 0 || len(s) < len(word) {
		return false
	}
	limit := len(s) - len(word)
	for i := 0; i <= limit; i++ {
		if i > 0 && isWordByte(s[i-1]) {
			continue
		}
		end := i + len(word)
		if end < len(s) && isWordByte(s[end]) {
			continue
		}
		if equalFoldASCII(s[i:end], word) {
			return true
		}
	}
	return false
}

// DetectPrivileges inspects a command string for privilege escalation tokens.
// It detects Unix privilege escalators (sudo, doas, pkexec, su) and Windows
// elevation tokens (runas, admin).
func DetectPrivileges(cmd string) []string {
	var privs []string

	if containsWordFold(cmd, "sudo") {
		privs = append(privs, "sudo")
	}
	if containsWordFold(cmd, "gsudo") {
		privs = append(privs, "gsudo")
	}
	if containsWordFold(cmd, "doas") {
		privs = append(privs, "doas")
	}
	if containsWordFold(cmd, "pkexec") {
		privs = append(privs, "pkexec")
	}
	if platform.ContainsFold(cmd, "su") && getReSu().MatchString(cmd) {
		privs = append(privs, "su")
	}
	if platform.ContainsFold(cmd, "runas") && getReRunas().MatchString(cmd) {
		privs = append(privs, "runas")
	}
	if platform.ContainsFold(cmd, "admin") && getReAdmin().MatchString(cmd) {
		privs = append(privs, "admin")
	}

	// Tokenized pass catches quote-split escalators (e.g. s'u'do), backslash
	// escapes (\su, s\udo), and inline shell/env payloads (sh -c "su -c id",
	// bash -lc "sudo id", powershell -command "su -c id", env --split-string=...).
	if strings.ContainsAny(cmd, `'"\-/`) {
		seen := make(map[string]bool, len(privs))
		for _, p := range privs {
			seen[p] = true
		}
		for _, p := range extractInlinePrivileges(cmd, 0) {
			if !seen[p] {
				seen[p] = true
				privs = append(privs, p)
			}
		}
	}
	return privs
}
