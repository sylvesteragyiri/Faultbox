package dashboard

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// tableForm is the state of a page with one sortable table and a list of runs
// or failures below it, from its query string: Commands, Notifications, Mail
// and Cache. The most failures come first until another column is chosen. Links
// built from it keep everything but the part they change.
type tableForm struct {
	path    string
	columns []sortColumn
	Days    int // 7, 14 or 30
	Q       string
	Runs    string // which list is shown; "" for failure reasons
	Page    int    // of the table
	Store   string // the cache store whose patterns are listed; "" for all, and on the other pages
	sortOrder
}

func parseTableForm(r *http.Request, path string, days int, columns []sortColumn, lists ...string) tableForm {
	q := r.URL.Query()
	f := tableForm{path: path, columns: columns, Days: days, Q: searchText(q.Get("q")), Page: parsePage(q), sortOrder: parseSortOrder(q, columns, store.SortFailing)}
	if runs := q.Get("runs"); slices.Contains(lists, runs) {
		f.Runs = runs
	}
	return f
}

// parsePage reads a page's number, from 1.
func parsePage(q url.Values) int {
	page, _ := strconv.Atoi(q.Get("page"))
	return max(1, min(page, store.MaxIssuePage))
}

// tablePager says which rows of a table are shown, for the links below it
// ("table_pager" in partials/tables.html).
type tablePager struct {
	Page, Size, First, Last, Total int
}

// loadPage loads one page of a table: q.Limit rows from *page on. When that
// page is gone, as with an old link, it loads the first and sets *page to 1.
func loadPage[T any](page *int, q store.StatsQuery, load func(store.StatsQuery) ([]T, int, error)) ([]T, tablePager, error) {
	q.Offset = (*page - 1) * q.Limit
	rows, total, err := load(q)
	if err == nil && len(rows) == 0 && *page > 1 {
		*page, q.Offset = 1, 0
		rows, total, err = load(q)
	}
	return rows, tablePager{Page: *page, Size: q.Limit, First: q.Offset + 1, Last: q.Offset + len(rows), Total: total}, err
}

// maxSearch bounds a search box's text, in bytes.
const maxSearch = 200

// searchText trims a search box's text and bounds its length.
func searchText(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxSearch {
		s = strings.ToValidUTF8(s[:maxSearch], "")
	}
	return s
}

// Path is the page's address without its state.
func (f tableForm) Path() string { return f.path }

// url encodes the form, leaving out defaults so URLs stay short.
func (f tableForm) url() string {
	v := url.Values{}
	for k, val := range f.Hidden() {
		v.Set(k, val)
	}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	if f.Page > 1 {
		v.Set("page", strconv.Itoa(f.Page))
	}
	if enc := v.Encode(); enc != "" {
		return f.path + "?" + enc
	}
	return f.path
}

// Hidden lists the state the search form must carry along.
func (f tableForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Days != 30 {
		out["range"] = strconv.Itoa(f.Days) + "d"
	}
	if f.Runs != "" {
		out["runs"] = f.Runs
	}
	if f.Store != "" {
		out["store"] = f.Store
	}
	f.addTo(out, f.columns, store.SortFailing)
	return out
}

// RangeURL changes the time range.
func (f tableForm) RangeURL(days int) string { f.Days, f.Page = days, 1; return f.url() }

// RunsURL switches the list of runs or failures and scrolls to it.
func (f tableForm) RunsURL(runs string) string { f.Runs = runs; return f.url() + "#runs" }

// SearchURL searches the table and scrolls to it.
func (f tableForm) SearchURL(q string) string { f.Q, f.Page = q, 1; return f.url() + "#table" }

// StoreURL lists one cache store's patterns, or every store's, and scrolls to
// them.
func (f tableForm) StoreURL(name string) string { f.Store, f.Page = name, 1; return f.url() + "#table" }

// Columns lists the table's columns.
func (f tableForm) Columns() []sortColumn { return f.columns }

// SortURL orders the table by a column, or reverses it if it already is, from
// the first page.
func (f tableForm) SortURL(c sortColumn) string {
	f.sortOrder, f.Page = f.by(c), 1
	return f.url()
}

// PageURL links to another page of the table.
func (f tableForm) PageURL(page int) string { f.Page = page; return f.url() }

// query is the store's form of the search and order.
func (f tableForm) query(limit int) store.StatsQuery {
	return store.StatsQuery{Search: f.Q, Sort: f.Sort, Asc: f.Asc, Limit: limit}
}
