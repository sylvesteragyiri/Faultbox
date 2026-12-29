// Package sqlmask takes the values out of SQL statements before they are
// stored or shown.
package sqlmask

import (
	"regexp"
	"strings"
)

// quotedNameRe is what a double-quoted part of a statement may hold to be a
// name rather than a value: MySQL quotes values that way too.
var quotedNameRe = regexp.MustCompile(`^[A-Za-z0-9_$.]{1,64}$`)

// Mask replaces the values in a statement with "?" and drops comments, so
// a misconfigured client can't store them. The SDK already did both
// (QueryMonitor), knowing the database; this pass doesn't, so when in doubt it
// masks. A statement without values comes out as it went in, with runs of
// whitespace as one space.
func Mask(s string) string { return mask(s, false) }

// MaskPostgres is Mask for a statement read from a PostgreSQL server, values
// and all. It also knows dollar quotes ($$…$$, $tag$…$tag$) and that comments
// nest. The server cuts long statements off: a value without its end is
// masked to the end.
func MaskPostgres(s string) string { return mask(s, true) }

func mask(s string, postgres bool) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false // whether whitespace or a comment came before
	last := byte(0)
	put := func(part string) {
		if part == "" {
			return
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(part)
		last = part[len(part)-1]
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c <= ' ' || c == 0x7f:
			space = true
			i++
		case strings.HasPrefix(s[i:], "/*"):
			space = true
			if postgres {
				i = endOfNestedComment(s, i)
			} else {
				i = endAfter(s, i+2, "*/")
			}
		case strings.HasPrefix(s[i:], "--"):
			space = true
			i = endAfter(s, i+2, "\n")
		case c == '\'':
			i = endOfQuoted(s, i)
			put("?")
		case postgres && c == '$' && dollarTag(s[i:]) != "":
			tag := dollarTag(s[i:])
			i = endAfter(s, i+len(tag), tag)
			put("?")
		case c == '"':
			end := endOfQuoted(s, i)
			if part := s[i:end]; len(part) > 2 && quotedNameRe.MatchString(part[1:len(part)-1]) {
				put(part)
			} else {
				put("?")
			}
			i = end
		case c == '`':
			end := endOfQuoted(s, i)
			put(s[i:end])
			i = end
		case isDigit(c) && (space || !isWordByte(last)):
			for i < len(s) && (isWordByte(s[i]) || s[i] == '.') {
				i++
			}
			put("?")
		case isWordByte(c):
			start := i
			for i < len(s) && isWordByte(s[i]) {
				i++
			}
			put(s[start:i])
		default:
			put(s[i : i+1])
			i++
		}
	}
	return b.String()
}

// dollarTagRe is what opens and closes a dollar-quoted value. A parameter such
// as $1 isn't one: a tag can't start with a digit.
var dollarTagRe = regexp.MustCompile(`^\$([A-Za-z_\x80-\x{10FFFF}][A-Za-z0-9_\x80-\x{10FFFF}]*)?\$`)

func dollarTag(s string) string { return dollarTagRe.FindString(s) }

// endOfNestedComment is the position after the comment starting at i, with
// the comments inside it.
func endOfNestedComment(s string, i int) int {
	for depth := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "/*"):
			depth++
			i += 2
		case strings.HasPrefix(s[i:], "*/"):
			i += 2
			if depth--; depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(s)
}

// endAfter is the position after the next marker, or the end.
func endAfter(s string, from int, marker string) int {
	if i := strings.Index(s[from:], marker); i >= 0 {
		return from + i + len(marker)
	}
	return len(s)
}

// endOfQuoted is the position after the quoted part starting at i. A doubled
// quote is part of it, and one that never ends runs to the end. So does one
// with a backslash before a quote: that ends a value in PostgreSQL but not in
// MySQL, and guessing wrong would take the rest of the value for SQL.
func endOfQuoted(s string, i int) int {
	quote := s[i]
	for i++; i < len(s); i++ {
		if s[i] != quote {
			continue
		}
		if i+1 < len(s) && s[i+1] == quote {
			i++
			continue
		}
		if s[i-1] == '\\' && quote != '`' {
			return len(s)
		}
		return i + 1
	}
	return len(s)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isWordByte reports whether c can be part of a name; bytes above ASCII are
// letters of another script.
func isWordByte(c byte) bool {
	return c == '_' || c == '$' || isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'z') || c >= 0x80
}
