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
	first := strings.Index(s, home)
	if first < 0 {
		return s
	}
	var b strings.Builder
	rest := s
	offset := 0
	for {
		var i int
		if offset == 0 {
			i = first
		} else {
			i = strings.Index(rest, home)
		}
		if i < 0 {
			if b.Len() == 0 {
				return s
			}
			b.WriteString(rest)
			return b.String()
		}
		end := i + len(home)
		if (i > 0 && pathByte(rest[i-1])) || (i == 0 && offset > 0 && pathByte(s[offset-1])) || continues(rest, end) {
			if b.Len() > 0 {
				b.WriteString(rest[:end])
			}
			offset += end
			rest = rest[end:]
			continue
		}
		if b.Len() == 0 {
			b.Grow(len(s))
			b.WriteString(s[:offset+i])
		} else {
			b.WriteString(rest[:i])
		}
		b.WriteByte('~')
		offset += end
		rest = rest[end:]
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
