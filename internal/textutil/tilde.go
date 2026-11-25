package textutil

import "strings"

// Tilde is s with every path in home written from ~ instead: home itself
// becomes ~, and home/x becomes ~/x, wherever it starts a path in s (so
// /Users/sam leaves /Users/samantha and /x/Users/sam alone). A home of ""
// or / changes nothing.
func Tilde(s, home string) string {
	home = strings.TrimSuffix(home, "/")
	if home == "" {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(s, home)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := i + len(home)
		if (i > 0 && pathByte(s[i-1])) || continues(s, end) {
			b.WriteString(s[:end])
			s = s[end:]
			continue
		}
		b.WriteString(s[:i])
		b.WriteByte('~')
		s = s[end:]
	}
}

// continues reports whether a name goes on at s[i], past a match of home:
// a / starts what is in home, and a full stop that ends a sentence ends
// the path.
func continues(s string, i int) bool {
	switch {
	case i == len(s) || s[i] == '/':
		return false
	case s[i] == '.':
		return i+1 < len(s) && pathByte(s[i+1])
	}
	return pathByte(s[i])
}

// pathByte reports whether c can be part of a path's name, or its
// separator.
func pathByte(c byte) bool {
	return c == '/' || c == '.' || c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}
