package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestHighlightSQL(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]string{
		"":                                     "",
		"?":                                    "?",
		"select * from `users` where `id` = ?": "[select] * [from] <`users`> [where] <`id`> = ?",
		`SELECT "a"."from" FROM [b c]`:         `[SELECT] <"a">.<"from"> [FROM] <[b c]>`,
		"select selected, from_id, größe":      "[select] selected, from_id, größe", // whole words only
		"select `cut…":                         "[select] `cut…",                    // never closed
		"select '<b>'":                         "[select] '<b>'",
	} {
		var got, plain strings.Builder
		for _, tok := range highlightSQL(sql) {
			plain.WriteString(tok.Text)
			switch tok.Class {
			case "sql-word":
				got.WriteString("[" + tok.Text + "]")
			case "sql-name":
				got.WriteString("<" + tok.Text + ">")
			default:
				got.WriteString(tok.Text)
			}
		}
		if got.String() != want || plain.String() != sql {
			t.Errorf("%q = %q, want %q", sql, got.String(), want)
		}
	}
}

func TestQueryFormSorts(t *testing.T) {
	t.Parallel()
	for target, want := range map[string]struct {
		sort store.StatsSort
		asc  bool
		url  string
	}{
		"/queries":                              {store.SortTotal, false, "/queries"},
		"/queries?sort=nonsense&dir=up":         {store.SortTotal, false, "/queries"},
		"/queries?dir=asc":                      {store.SortTotal, true, "/queries?dir=asc"},
		"/queries?sort=query":                   {store.SortQuery, true, "/queries?sort=query"}, // names start with A
		"/queries?sort=query&dir=desc":          {store.SortQuery, false, "/queries?dir=desc&sort=query"},
		"/queries?sort=per_run":                 {store.SortTotal, false, "/queries"}, // the other table's
		"/queries?view=sources&sort=runs":       {store.SortRuns, false, "/queries?sort=runs&view=sources"},
		"/queries?view=sources&connection=a":    {store.SortPerRun, false, "/queries?view=sources"},
		"/queries?connection=a&repeated=1":      {store.SortTotal, false, "/queries?connection=a&repeated=1"},
		"/queries?connection=&repeated=yes&q=+": {store.SortTotal, false, "/queries"},
	} {
		f := parseQueryForm(httptest.NewRequestWithContext(t.Context(), "GET", target, nil), 0)
		if f.Sort != want.sort || f.Asc != want.asc || f.url() != want.url {
			t.Errorf("%s = %s, %v, %s", target, f.Sort, f.Asc, f.url())
		}
	}
	f := parseQueryForm(httptest.NewRequestWithContext(t.Context(), "GET", "/queries?sort=calls", nil), 0)
	calls, query := queryColumns[2], queryColumns[0]
	if got := f.SortURL(calls); got != "/queries?dir=asc&sort=calls" {
		t.Errorf("the column in use should reverse: %s", got)
	}
	if got := f.SortURL(query); got != "/queries?sort=query" {
		t.Errorf("another column should start its own way: %s", got)
	}
	f.Asc = true
	if got := f.SortURL(calls); got != "/queries?sort=calls" {
		t.Errorf("and reverse back: %s", got)
	}
}
