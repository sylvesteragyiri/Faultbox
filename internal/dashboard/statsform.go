package dashboard

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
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
	Runs  string   // which failure or run list is shown; "" is the default one
}

func parseStatsForm(r *http.Request, path string, days int, sorts []choice, lists ...string) statsForm {
	q := r.URL.Query()
	f := statsForm{Path: path, Days: days, Q: searchText(q.Get("q")), Sort: sortValue(q.Get("sort"), sorts), Sorts: sorts}
	if runs := q.Get("runs"); slices.Contains(lists, runs) {
		f.Runs = runs
	}
	return f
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
	if f.Runs != "" {
		v.Set("runs", f.Runs)
	}
	if enc := v.Encode(); enc != "" {
		return f.Path + "?" + enc
	}
	return f.Path
}

// RangeURL changes the time range.
func (f statsForm) RangeURL(days int) string { f.Days = days; return f.url() }

// RunsURL switches the failure or run list and scrolls to it.
func (f statsForm) RunsURL(runs string) string { f.Runs = runs; return f.url() + "#runs" }

// ClearURL drops the search.
func (f statsForm) ClearURL() string { f.Q = ""; return f.url() }

// Hidden lists the state the search form must carry along.
func (f statsForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Days != 30 {
		out["range"] = strconv.Itoa(f.Days) + "d"
	}
	if f.Runs != "" {
		out["runs"] = f.Runs
	}
	return out
}

// query is the store's form of the search and order.
func (f statsForm) query(limit int) store.StatsQuery {
	return store.StatsQuery{Search: f.Q, Sort: store.StatsSort(f.Sort), Limit: limit}
}
