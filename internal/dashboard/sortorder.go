package dashboard

import (
	"net/url"
	"slices"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// sortColumn is a column of a table that its columns order. One without a
// Sort is only a heading.
type sortColumn struct {
	Sort  store.StatsSort
	Label string
	Class string
	Title string
	Text  bool // starts ascending: names with A, times to come with the soonest; the rest start with the highest
}

// sortOrder is the column that orders a table, and which way.
type sortOrder struct {
	Sort store.StatsSort
	Asc  bool
}

func startsAsc(columns []sortColumn, sort store.StatsSort) bool {
	return slices.ContainsFunc(columns, func(c sortColumn) bool { return c.Sort == sort && c.Text })
}

// parseSortOrder reads the order from the query string; an unknown column
// means the fallback.
func parseSortOrder(q url.Values, columns []sortColumn, fallback store.StatsSort) sortOrder {
	o := sortOrder{Sort: fallback}
	for _, c := range columns {
		if c.Sort != "" && string(c.Sort) == q.Get("sort") {
			o.Sort = c.Sort
		}
	}
	o.Asc = startsAsc(columns, o.Sort)
	switch q.Get("dir") {
	case "asc":
		o.Asc = true
	case "desc":
		o.Asc = false
	}
	return o
}

// addTo adds the order to a URL's or form's values, unless it is the default.
func (o sortOrder) addTo(out map[string]string, columns []sortColumn, fallback store.StatsSort) {
	if o.Sort == "" { // a link to the page as it opens
		return
	}
	if o.Sort != fallback {
		out["sort"] = string(o.Sort)
	}
	if o.Asc != startsAsc(columns, o.Sort) {
		out["dir"] = map[bool]string{true: "asc", false: "desc"}[o.Asc]
	}
}

// by orders by a column, or reverses the order if it already does.
func (o sortOrder) by(c sortColumn) sortOrder {
	if c.Sort == o.Sort {
		return sortOrder{o.Sort, !o.Asc}
	}
	return sortOrder{c.Sort, c.Text}
}
