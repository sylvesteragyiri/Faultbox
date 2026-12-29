package dashboard

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// What the pages about monitored Redis, PostgreSQL and Typesense servers share.

// serverRange is a choice of time range on those pages.
type serverRange struct {
	Value  string // in the URL
	Label  string // on the control
	Text   string // in a sentence: "in the last 24 hours"
	Per    string // what one point of the charts covers
	Window store.RedisWindow
	scale  chartScale
}

// serverRanges lists the choices. The first one is the default: these pages are
// mostly about now. The figures are levels, not counts, so their steps are
// finer than the other pages'.
var serverRanges = []serverRange{
	{"24h", "24 hours", "24 hours", "half hour", store.RedisWindow{Step: 30 * time.Minute, Steps: 48},
		chartScale{tip: "Mon 15:04 UTC", row: "2006-01-02 15:04", label: "15:04", unit: "From (UTC)", every: 12}},
	{"7d", "7 days", "7 days", "3 hours", store.RedisWindow{Step: 3 * time.Hour, Steps: 56},
		chartScale{tip: "Mon 2 Jan 15:04 UTC", row: "2006-01-02 15:04", label: "2 Jan", unit: "From (UTC)", every: 8}},
	{"30d", "30 days", "30 days", "12 hours", store.RedisWindow{Step: 12 * time.Hour, Steps: 60},
		chartScale{tip: "Mon 2 Jan 15:04 UTC", row: "2006-01-02 15:04", label: "2 Jan", unit: "From (UTC)", every: 14}},
}

// serverState is the one-word health shown beside a server.
type serverState struct {
	Label string
	Badge string
}

// serverView is what a list of servers or a server's page shows, from the
// query string.
type serverView struct {
	list, path string // the list's path, and the page's own
	columns    []sortColumn
	Range      serverRange
	sortOrder
}

func parseServerView(r *http.Request, list, path string, columns []sortColumn) serverView {
	v := serverView{list: list, path: path, columns: columns, Range: serverRanges[0]}
	for _, rg := range serverRanges {
		if rg.Value == r.URL.Query().Get("range") {
			v.Range = rg
		}
	}
	return v
}

func (v serverView) url() string {
	order := map[string]string{}
	v.addTo(order, v.columns, store.SortState)
	q := url.Values{}
	for name, value := range order {
		q.Set(name, value)
	}
	if v.Range.Value != serverRanges[0].Value {
		q.Set("range", v.Range.Value)
	}
	if enc := q.Encode(); enc != "" {
		return v.path + "?" + enc
	}
	return v.path
}

// Ranges lists the time ranges; RangeURL changes to one.
func (v serverView) Ranges() []serverRange { return serverRanges }

// RangeURL changes the time range.
func (v serverView) RangeURL(rg serverRange) string { v.Range = rg; return v.url() }

// LongestURL changes to the longest range; Longest reports whether it is set.
func (v serverView) LongestURL() string { return v.RangeURL(serverRanges[len(serverRanges)-1]) }

// Longest reports whether there is no longer range to look at.
func (v serverView) Longest() bool {
	return v.Range.Value == serverRanges[len(serverRanges)-1].Value
}

// Columns lists the servers table's columns.
func (v serverView) Columns() []sortColumn { return v.columns }

// SortURL orders the servers by a column, or reverses the order.
func (v serverView) SortURL(c sortColumn) string { v.sortOrder = v.by(c); return v.url() }

// ServerURL links to a server's page in the same time range.
func (v serverView) ServerURL(id int64) string {
	return serverView{path: v.list + "/" + strconv.FormatInt(id, 10), Range: v.Range}.url()
}

// ListURL links back to the list in the same time range.
func (v serverView) ListURL() string { return serverView{path: v.list, Range: v.Range}.url() }

// serverOrder is how a list of servers of type R can be ordered.
type serverOrder[R any] struct {
	name    func(R) string
	urgency func(R) int64         // the default order, highest first
	figure  func(R) (int64, bool) // of the chosen column; false for a server without it
	known   bool                  // whether the chosen column has figures
}

// sortServers orders the servers. Ones without the figure come last either
// way, and equal ones keep the default order.
func sortServers[R any](rows []R, o sortOrder, by serverOrder[R]) {
	slices.SortStableFunc(rows, func(a, b R) int {
		urgency := cmp.Compare(by.urgency(b), by.urgency(a))
		order := -urgency
		switch {
		case o.Sort == store.SortName:
			order = cmp.Compare(strings.ToLower(by.name(a)), strings.ToLower(by.name(b)))
		case by.known:
			x, hasX := by.figure(a)
			y, hasY := by.figure(b)
			if hasX != hasY {
				if hasX {
					return -1
				}
				return 1
			}
			order = cmp.Compare(x, y)
		}
		if !o.Asc {
			order = -order
		}
		return cmp.Or(order, urgency)
	})
}

// serverSpark draws a figure over time, repeating the last one where it's
// unknown (-1). It is empty until there are two.
func serverSpark(values []int64) string {
	var known []int64
	for _, v := range values {
		if v < 0 {
			if len(known) == 0 {
				continue
			}
			v = known[len(known)-1]
		}
		known = append(known, v)
	}
	if len(known) < 2 {
		return ""
	}
	return sparkline(known)
}
