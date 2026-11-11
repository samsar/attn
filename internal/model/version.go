package model

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// Claude Code's versions, as its native installer names each file
// (~/.local/share/claude/versions/2.1.301) and its session registry
// records them, order as semver: a pre-release (after a dash) comes before
// its release, and build metadata (after a +) is ignored.

// version is a parsed version; pre is empty for a release.
type version struct {
	core [3]uint64
	pre  []string
}

// parseVersion parses s as a semver version, or reports that it isn't one.
func parseVersion(s string) (version, bool) {
	s, _, _ = strings.Cut(s, "+")
	s, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return version{}, false
	}
	var v version
	for i, p := range parts {
		n, ok := number(p)
		if !ok {
			return version{}, false
		}
		v.core[i] = n
	}
	if !hasPre {
		return v, true
	}
	v.pre = strings.Split(pre, ".")
	for _, id := range v.pre {
		if id == "" || strings.ContainsFunc(id, notIdentifier) {
			return version{}, false
		}
	}
	return v, true
}

// notIdentifier reports whether r can't be in a pre-release identifier.
func notIdentifier(r rune) bool {
	return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '-'
}

// number parses a version number: digits, with no leading zero except 0.
func number(s string) (uint64, bool) {
	if s == "" || len(s) > 1 && s[0] == '0' || strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

// compare orders v and w by semver precedence.
func (v version) compare(w version) int {
	if c := slices.Compare(v.core[:], w.core[:]); c != 0 {
		return c
	}
	switch {
	case len(v.pre) == 0 && len(w.pre) == 0:
		return 0
	case len(v.pre) == 0:
		return 1
	case len(w.pre) == 0:
		return -1
	}
	for i := range min(len(v.pre), len(w.pre)) {
		if c := comparePre(v.pre[i], w.pre[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(v.pre), len(w.pre))
}

// comparePre orders two pre-release identifiers.
func comparePre(a, b string) int {
	na, aNum := number(a)
	nb, bNum := number(b)
	switch {
	case aNum && bNum:
		return cmp.Compare(na, nb)
	case aNum:
		return -1
	case bNum:
		return 1
	}
	return strings.Compare(a, b)
}

// IsVersion reports whether s is a version as Claude names them.
func IsVersion(s string) bool {
	_, ok := parseVersion(s)
	return ok
}

// CompareVersions orders versions a and b as -1, 0 or +1; ok is false
// when either isn't a version.
func CompareVersions(a, b string) (order int, ok bool) {
	va, okA := parseVersion(a)
	vb, okB := parseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	return va.compare(vb), true
}

// Behind reports whether running is older than installed, so a session on
// it can be restarted onto installed. False when either isn't a version.
func Behind(running, installed string) bool {
	order, ok := CompareVersions(running, installed)
	return ok && order < 0
}
