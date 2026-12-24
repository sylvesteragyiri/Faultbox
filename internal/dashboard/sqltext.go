package dashboard

import (
	"regexp"
	"strings"
)

// sqlToken is a piece of a statement, with the CSS class that colors it.
type sqlToken struct{ Class, Text string }

// sqlTokenRe finds quoted names and words; the rest stays as it is.
var sqlTokenRe = regexp.MustCompile("\"[^\"]*\"|`[^`]*`|\\[[^\\]]*\\]|[\\pL_][\\pL\\pN_$]*")

var sqlKeywords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`select insert update delete replace merge into from where and or not in is null like ilike between
		exists as on using join inner left right full outer cross lateral union all distinct group order by having limit offset fetch
		next rows only top values set default returning conflict do nothing duplicate key case when then else end asc desc with
		recursive over partition for share lock create alter drop truncate table index view if add column primary foreign references
		constraint begin commit rollback savepoint call true false interval`) {
		m[w] = true
	}
	return m
}()

// highlightSQL splits a statement for coloring: keywords and quoted names.
// The template escapes each piece.
func highlightSQL(s string) []sqlToken {
	var out []sqlToken
	at := 0
	for _, m := range sqlTokenRe.FindAllStringIndex(s, -1) {
		text, class := s[m[0]:m[1]], ""
		switch {
		case strings.ContainsRune("\"`[", rune(text[0])):
			class = "sql-name"
		case sqlKeywords[strings.ToLower(text)]:
			class = "sql-word"
		default:
			continue
		}
		if m[0] > at {
			out = append(out, sqlToken{Text: s[at:m[0]]})
		}
		out = append(out, sqlToken{class, text})
		at = m[1]
	}
	if at < len(s) {
		out = append(out, sqlToken{Text: s[at:]})
	}
	return out
}
