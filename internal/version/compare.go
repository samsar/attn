package version

import (
	"regexp"
	"strconv"
	"strings"
)

// release is a released version, as a build of one and its tag say it.
var release = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)

// IsRelease reports whether this attn is a released version, rather than one
// built from the source between two.
func IsRelease() bool { return release.MatchString(Version) }

// Newer reports whether released version a is newer than b; false where either
// isn't one.
func Newer(a, b string) bool {
	x, y := release.FindStringSubmatch(a), release.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i < len(x); i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	return false
}

// Tag is released version v as its tag says it: v1.2.3.
func Tag(v string) string { return "v" + strings.TrimPrefix(v, "v") }
