// Package version implements semver and git-describe version parsing
// and comparison.
package version

import (
	"fmt"
	"strconv"
	"strings"
)

// Version is a parsed upp version string in one of the shapes produced
// by `git describe --tags --always --dirty`: vX.Y.Z, vX.Y.Z-N-gHASH,
// vX.Y.Z-N-gHASH-dirty — or the literal "dev" fallback.
//
// Tag holds the 3-part numeric tag prefix; Dirty marks a build with
// uncommitted changes; Dev marks an untagged development build.
// Dev and Dirty builds are treated as development builds by the update
// flow (no update claim, no network), but still compare by tag prefix.
type Version struct {
	Tag   [3]int
	Dirty bool
	Dev   bool
}

// Parse parses a version string into a Version. Any shape outside the
// git-describe grammar above fails closed with an error.
func Parse(s string) (Version, error) {
	if s == "" {
		return Version{}, fmt.Errorf("version: empty version string")
	}
	if s == "dev" {
		return Version{Dev: true}, nil
	}
	if !strings.HasPrefix(s, "v") {
		return Version{}, fmt.Errorf("version: %q: missing \"v\" prefix", s)
	}

	body := strings.TrimPrefix(s, "v")
	tagPart, suffix, _ := strings.Cut(body, "-")
	tag, err := parseTag(tagPart)
	if err != nil {
		return Version{}, fmt.Errorf("version: %q: %w", s, err)
	}

	dirty := false
	// The leading "-" before the suffix was consumed by Cut above, so a
	// clean-tag dirty build arrives as suffix "dirty" while an untagged
	// dirty build arrives as "N-gHASH-dirty".
	if suffix == "dirty" {
		dirty = true
		suffix = ""
	} else if rest, ok := strings.CutSuffix(suffix, "-dirty"); ok {
		dirty = true
		suffix = rest
	}
	if suffix != "" {
		if err := parseDescribeSuffix(suffix); err != nil {
			return Version{}, fmt.Errorf("version: %q: %w", s, err)
		}
	}

	return Version{Tag: tag, Dirty: dirty}, nil
}

// parseTag parses the "X.Y.Z" prefix into three non-negative integers.
func parseTag(s string) ([3]int, error) {
	var tag [3]int
	p0, rest, ok := strings.Cut(s, ".")
	if !ok {
		return tag, fmt.Errorf("tag %q must be X.Y.Z", s)
	}
	p1, p2, ok := strings.Cut(rest, ".")
	if !ok || strings.Contains(p2, ".") {
		return tag, fmt.Errorf("tag %q must be X.Y.Z", s)
	}

	n0, err0 := strconv.Atoi(p0)
	if err0 != nil || n0 < 0 {
		return tag, fmt.Errorf("tag %q: component %q is not a non-negative integer", s, p0)
	}
	tag[0] = n0

	n1, err1 := strconv.Atoi(p1)
	if err1 != nil || n1 < 0 {
		return tag, fmt.Errorf("tag %q: component %q is not a non-negative integer", s, p1)
	}
	tag[1] = n1

	n2, err2 := strconv.Atoi(p2)
	if err2 != nil || n2 < 0 {
		return tag, fmt.Errorf("tag %q: component %q is not a non-negative integer", s, p2)
	}
	tag[2] = n2

	return tag, nil
}

// parseDescribeSuffix validates the "N-gHASH" part of an untagged
// git-describe build: a decimal commit count followed by a hex hash.
func parseDescribeSuffix(s string) error {
	i := strings.LastIndex(s, "-g")
	if i <= 0 {
		return fmt.Errorf("expected -N-gHASH describe suffix, got %q", s)
	}
	if _, err := strconv.Atoi(s[:i]); err != nil {
		return fmt.Errorf("expected decimal commit count in %q", s)
	}
	hash := s[i+2:]
	if hash == "" {
		return fmt.Errorf("empty commit hash in %q", s)
	}
	for i := 0; i < len(hash); i++ {
		b := hash[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return fmt.Errorf("commit hash %q is not hexadecimal", hash)
		}
	}
	return nil
}

// Compare returns -1, 0, or +1 comparing v's tag prefix with o's
// numerically. Untagged -N-gHASH builds and dirty builds compare by
// their tag prefix only; "dev" has a zero tag and compares below any
// release. The update flow gates on Dev/Dirty before comparing.
func (v Version) Compare(o Version) int {
	for i := 0; i < 3; i++ {
		switch {
		case v.Tag[i] < o.Tag[i]:
			return -1
		case v.Tag[i] > o.Tag[i]:
			return 1
		}
	}
	return 0
}

// ExtractVersionFromString attempts to extract a version string from command output or a version header.
// It looks for semver-like patterns (v1.2.3, 1.2.3, 1.2.3-rc1, etc.) in each line.
// Returns empty string if no version token is found.
func ExtractVersionFromString(s string) string {
	for len(s) > 0 {
		var line string
		line, s, _ = strings.Cut(s, "\n")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		version := findVersionInLine(line)
		if version != "" {
			return version
		}
	}
	return ""
}

// ExtractVersionFromOutput extracts a version string from command output,
// falling back to the entire raw output string if no version token is identified.
func ExtractVersionFromOutput(s string) string {
	v := ExtractVersionFromString(s)
	if v != "" {
		return v
	}
	return s
}

// findVersionInLine scans a line for a version-like token without heap allocations.
func findVersionInLine(line string) string {
	for len(line) > 0 {
		// Skip leading whitespace
		i := 0
		for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r') {
			i++
		}
		line = line[i:]
		if len(line) == 0 {
			break
		}
		// Find token boundary
		j := 0
		for j < len(line) && line[j] != ' ' && line[j] != '\t' && line[j] != '\r' {
			j++
		}
		field := line[:j]
		line = line[j:]

		cleaned := trimPunctuation(field)
		if IsVersionLike(cleaned) {
			return cleaned
		}
	}
	return ""
}

// trimPunctuation strips leading and trailing delimiters ((),:;) using sub-slicing (0 allocs).
func trimPunctuation(s string) string {
	start := 0
	for start < len(s) && isPunctuation(s[start]) {
		start++
	}
	end := len(s)
	for end > start && isPunctuation(s[end-1]) {
		end--
	}
	return s[start:end]
}

func isPunctuation(b byte) bool {
	return b == '(' || b == ')' || b == ',' || b == ':' || b == ';' ||
		b == '[' || b == ']' || b == '"' || b == '\''
}

// IsVersionLike returns true if the string looks like a version number.
func IsVersionLike(s string) bool {
	if s == "" {
		return false
	}
	start := 0
	for start < len(s) && ((s[start] >= 'a' && s[start] <= 'z') || (s[start] >= 'A' && s[start] <= 'Z')) {
		start++
	}
	if start >= len(s) {
		return false
	}
	if s[start] < '0' || s[start] > '9' {
		return false
	}
	dotFound := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if c == '.' {
			dotFound = true
		} else if (c < '0' || c > '9') && c != '-' && c != '+' {
			break
		}
	}
	return dotFound
}

// CompareSemver compares two semver strings (tolerating optional "v" prefix,
// "+build" metadata, 2-part versions like "1.20", and Go pre-release tags like
// "1.24rc1" / "1.24beta2") using SemVer 2.0.0 §11 precedence rules.
// Returns -1 if a < b, 0 if a == b, 1 if a > b. Returns 0 and false if either cannot be parsed.
func CompareSemver(a, b string) (int, bool) {
	ca, preA, okA := parseSemverParts(a)
	if !okA {
		return 0, false
	}
	cb, preB, okB := parseSemverParts(b)
	if !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if ca[i] < cb[i] {
			return -1, true
		}
		if ca[i] > cb[i] {
			return 1, true
		}
	}
	return comparePreRelease(preA, preB), true
}

func parseSemverParts(s string) ([3]int, string, bool) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	// Strip build metadata per SemVer 2.0.0 §10.
	s, _, _ = strings.Cut(s, "+")
	tagPart, pre, hasHyphen := strings.Cut(s, "-")
	// Normalize Go-style pre-releases such as "1.24rc1" or "1.24beta2".
	if !hasHyphen {
		for _, marker := range []string{"alpha", "beta", "rc"} {
			if idx := strings.Index(strings.ToLower(tagPart), marker); idx > 0 {
				num := tagPart[idx+len(marker):]
				pre = marker
				if num != "" {
					pre += "." + num
				}
				tagPart = tagPart[:idx]
				break
			}
		}
	}
	// Allow 2-part versions like "1.20" -> "1.20.0".
	if strings.Count(tagPart, ".") == 1 && tagPart != "" {
		tagPart += ".0"
	}
	tag, err := parseTag(tagPart)
	if err != nil {
		return [3]int{}, "", false
	}
	return tag, pre, true
}

// comparePreRelease implements SemVer 2.0.0 §11.4 precedence comparison.
func comparePreRelease(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return 1 // release > pre-release
	}
	if b == "" {
		return -1
	}
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	n := min(len(pa), len(pb))
	for i := 0; i < n; i++ {
		if pa[i] == pb[i] {
			continue
		}
		numA, isNumA := parseAllDigits(pa[i])
		numB, isNumB := parseAllDigits(pb[i])
		switch {
		case isNumA && isNumB:
			if numA < numB {
				return -1
			}
			return 1
		case isNumA:
			return -1 // numeric identifiers always have lower precedence
		case isNumB:
			return 1
		case pa[i] < pb[i]:
			return -1
		default:
			return 1
		}
	}
	if len(pa) < len(pb) {
		return -1
	}
	return 1
}

func parseAllDigits(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}
