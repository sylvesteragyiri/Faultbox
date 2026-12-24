package dashboard

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// maxSearch bounds a search box's text, in bytes.
const maxSearch = 200

// choice is one option of a sort control.
type choice struct {
	Value string
	Label string
}

// statsForm is the state of a telemetry page, from its query string: the
// time range, and its table's search and order. Links built from it keep
// everything but the part they change.
type statsForm struct {
	Path  string
	Days  int // 7, 14 or 30
	Q     string
	Sort  string
	Sorts []choice // the first one is the default
}

func parseStatsForm(r *http.Request, path string, days int, sorts []choice) statsForm {
	q := r.URL.Query()
	return statsForm{Path: path, Days: days, Q: searchText(q.Get("q")), Sort: sortValue(q.Get("sort"), sorts), Sorts: sorts}
}

// searchText trims a search box's text and bounds its length.
func searchText(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxSearch {
		s = strings.ToValidUTF8(s[:maxSearch], "")
	}
	return s
}

// sortValue returns v when it is one of the choices, and the first choice
// otherwise.
func sortValue(v string, sorts []choice) string {
	if slices.ContainsFunc(sorts, func(c choice) bool { return c.Value == v }) {
		return v
	}
	return sorts[0].Value
}

// url encodes the form, leaving out defaults so URLs stay short.
func (f statsForm) url() string {
	v := url.Values{}
	if f.Days != 30 {
		v.Set("range", strconv.Itoa(f.Days)+"d")
	}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	if f.Sort != f.Sorts[0].Value {
		v.Set("sort", f.Sort)
	}
	if enc := v.Encode(); enc != "" {
		return f.Path + "?" + enc
	}
	return f.Path
}

// RangeURL changes the time range.
func (f statsForm) RangeURL(days int) string { f.Days = days; return f.url() }

// ClearURL drops the search.
func (f statsForm) ClearURL() string { f.Q = ""; return f.url() }

// Hidden lists the state the search form must carry along.
func (f statsForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Days != 30 {
		out["range"] = strconv.Itoa(f.Days) + "d"
	}
	return out
}
