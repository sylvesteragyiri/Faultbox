package dashboard

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The Queries pages (P4): the database queries the monitored apps run, per
// shape and per request, job or command, and one shape with its examples. The
// time ranges are the Requests page's, and so is their reach: the charts of
// the last hour and day are exact, while the tables cover whole days.

const (
	queriesPath        = "/queries"
	queriesViewSources = "sources"
)

// queryColumn is a column of one of the two tables, which orders it.
type queryColumn struct {
	Sort  store.StatsSort
	Label string
	Class string
	Title string
	Text  bool // names, which start with A; numbers start with the highest
}

// The columns of the two tables, and the one they are ordered by at first.
var (
	queryColumns = []queryColumn{
		{Sort: store.SortQuery, Label: "Query", Text: true},
		{Sort: store.SortConnection, Label: "Connection", Class: "wide-col", Text: true},
		{Sort: store.SortCalls, Label: "Calls", Class: "num hide-sm"},
		{Sort: store.SortTotal, Label: "Total", Class: "num"},
		{Sort: store.SortAverage, Label: "Avg", Class: "num hide-sm"},
		{Sort: store.SortP95, Label: "p95", Class: "num", Title: "Approximate"},
	}
	querySourceColumns = []queryColumn{
		{Sort: store.SortSource, Label: "Request, job or command", Text: true},
		{Sort: store.SortRuns, Label: "Runs", Class: "num hide-sm", Title: "Runs that used the database"},
		{Sort: store.SortPerRun, Label: "Queries per run", Class: "num"},
		{Sort: store.SortMost, Label: "Most in one", Class: "num hide-sm"},
		{Sort: store.SortTimePerRun, Label: "Time per run", Class: "num"},
		{Sort: store.SortTotal, Label: "Total", Class: "num hide-sm"},
	}
)

// queryForm is the state of both pages, from the query string: the time
// range, the table shown with its filters and order, and one shape's examples.
type queryForm struct {
	Shape      int64 // 0 on the page of all queries
	Range      requestRange
	View       string // "" for shapes, or queriesViewSources
	Q          string
	Connection string // only this one; "" for all, and always for sources
	Repeated   bool   // only possible N+1s, likewise
	Sort       store.StatsSort
	Asc        bool
	Kind       string // one of store.QueryKinds or ""
	Page       int
}

func parseQueryForm(r *http.Request, shape int64) queryForm {
	q := r.URL.Query()
	f := queryForm{Shape: shape, Range: requestRanges[len(requestRanges)-1], Q: searchText(q.Get("q")), Kind: q.Get("kind")}
	if q.Get("view") == queriesViewSources {
		f.View = queriesViewSources
	} else if shape == 0 {
		f.Connection, f.Repeated = searchText(q.Get("connection")), q.Get("repeated") == "1"
	}
	f.Sort = f.defaultSort()
	for _, c := range f.Columns() {
		if string(c.Sort) == q.Get("sort") {
			f.Sort = c.Sort
		}
	}
	f.Asc = f.startsAsc(f.Sort)
	switch q.Get("dir") {
	case "asc":
		f.Asc = true
	case "desc":
		f.Asc = false
	}
	for _, rg := range f.Ranges() {
		if rg.Value == q.Get("range") {
			f.Range = rg
		}
	}
	if !slices.Contains(store.QueryKinds, f.Kind) {
		f.Kind = ""
	}
	f.Page, _ = strconv.Atoi(q.Get("page"))
	f.Page = max(1, f.Page)
	return f
}

// Path is the page's address without its state.
func (f queryForm) Path() string {
	if f.Shape > 0 {
		return queriesPath + "/" + strconv.FormatInt(f.Shape, 10)
	}
	return queriesPath
}

// url encodes the form, leaving out defaults so URLs stay short.
func (f queryForm) url() string {
	v := url.Values{}
	for k, val := range f.Hidden() {
		v.Set(k, val)
	}
	switch {
	case f.Shape == 0 && f.Q != "":
		v.Set("q", f.Q)
	case f.Shape > 0:
		if f.Kind != "" {
			v.Set("kind", f.Kind)
		}
		if f.Page > 1 {
			v.Set("page", strconv.Itoa(f.Page))
		}
	}
	if enc := v.Encode(); enc != "" {
		return f.Path() + "?" + enc
	}
	return f.Path()
}

// Hidden lists the state the search and filter forms must carry along.
func (f queryForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Shape == 0 {
		if f.View != "" {
			out["view"] = f.View
		}
		if f.Connection != "" {
			out["connection"] = f.Connection
		}
		if f.Repeated {
			out["repeated"] = "1"
		}
		if f.Sort != "" && f.Sort != f.defaultSort() {
			out["sort"] = string(f.Sort)
		}
		if f.Sort != "" && f.Asc != f.startsAsc(f.Sort) {
			out["dir"] = map[bool]string{true: "asc", false: "desc"}[f.Asc]
		}
	}
	if !f.Longest() {
		out["range"] = f.Range.Value
	}
	return out
}

// Ranges lists the time ranges. One shape only has totals per day.
func (f queryForm) Ranges() []requestRange {
	if f.Shape == 0 {
		return requestRanges
	}
	return slices.DeleteFunc(slices.Clone(requestRanges), func(rg requestRange) bool { return rg.Window.Recent > 0 })
}

// RangeURL changes the time range.
func (f queryForm) RangeURL(rg requestRange) string { f.Range, f.Page = rg, 1; return f.url() }

// LongestURL shows the longest range, for a page with nothing in this one.
func (f queryForm) LongestURL() string { return f.RangeURL(requestRanges[len(requestRanges)-1]) }

// Longest reports whether the longest range is selected.
func (f queryForm) Longest() bool {
	return f.Range.Value == requestRanges[len(requestRanges)-1].Value
}

// TabURL shows another table over the same range.
func (f queryForm) TabURL(view string) string { return queryForm{Range: f.Range, View: view}.url() }

// ShapeURL opens one shape, over the same range if it is one of days.
func (f queryForm) ShapeURL(id int64) string {
	to := queryForm{Shape: id, Range: f.Range}
	if f.Range.Window.Recent > 0 {
		to.Range = requestRanges[len(requestRanges)-1]
	}
	return to.url()
}

// ListURL goes back to every query over the same range.
func (f queryForm) ListURL() string { return queryForm{Range: f.Range}.url() }

// PageURL links to another page of the same examples.
func (f queryForm) PageURL(page int) string { f.Page = page; return f.url() }

// ClearURL drops the examples' filter.
func (f queryForm) ClearURL() string { return f.ShapeURL(f.Shape) }

// ConnectionURL shows one connection's queries, or every one's.
func (f queryForm) ConnectionURL(name string) string { f.Connection = name; return f.url() }

// RepeatedURL turns the filter on possible N+1s on or off.
func (f queryForm) RepeatedURL() string { f.Repeated = !f.Repeated; return f.url() }

// SortURL orders the table by a column, or reverses it if it already is.
func (f queryForm) SortURL(c queryColumn) string {
	if c.Sort == f.Sort {
		f.Asc = !f.Asc
	} else {
		f.Sort, f.Asc = c.Sort, c.Text
	}
	return f.url()
}

// Columns lists the shown table's columns.
func (f queryForm) Columns() []queryColumn {
	if f.View == queriesViewSources {
		return querySourceColumns
	}
	return queryColumns
}

func (f queryForm) defaultSort() store.StatsSort {
	if f.View == queriesViewSources {
		return store.SortPerRun
	}
	return store.SortTotal
}

func (f queryForm) startsAsc(sort store.StatsSort) bool {
	return slices.ContainsFunc(f.Columns(), func(c queryColumn) bool { return c.Sort == sort && c.Text })
}

// queryOverview loads what both pages show above their tables.
func (h *Handler) queryOverview(r *http.Request, sc store.TelemetryScope, form queryForm, data map[string]any) (store.QueryCounts, error) {
	summary, trend, connections, err := h.store.QueryOverview(r.Context(), sc, form.Range.Window, form.Shape, form.Connection)
	if err != nil {
		return summary, err
	}
	data["Summary"], data["Connections"] = summary, connections
	if summary.Queries > 0 {
		title := " per " + form.Range.Per + ", last " + form.Range.Text
		data["CountChart"] = newQueryCountChart("Queries"+title, trend, form.Range.scale)
		data["DurationChart"] = newQueryDurationChart("Query duration"+title, trend, form.Range.scale)
	}
	return summary, nil
}

func (h *Handler) queriesPage(w http.ResponseWriter, r *http.Request) {
	sc, names, _, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	policy, err := h.retention(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseQueryForm(r, 0)
	data := map[string]any{
		"Form":       form,
		"Limit":      statsLimit,
		"Other":      store.QueryOther,
		"ShapeCap":   store.QueryShapeCap,
		"SourceCap":  store.QuerySourceCap,
		"Names":      names,
		"ShortHours": policy.ShortHours,
		"ScopeName":  names[sc.ProjectID],
		"Env":        sc.Environment,
	}
	summary, err := h.queryOverview(r, sc, form, data)
	if err != nil {
		h.serverError(w, err)
		return
	}
	if summary.Queries > 0 {
		window := form.Range.Window
		q := store.QueryList{
			StatsQuery: store.StatsQuery{Search: form.Q, Sort: form.Sort, Limit: statsLimit},
			Asc:        form.Asc, Connection: form.Connection, Repeated: form.Repeated,
		}
		var total int
		if form.View == queriesViewSources {
			data["Sources"], total, err = h.store.QuerySources(r.Context(), sc, window, q)
		} else {
			data["Shapes"], total, err = h.store.QueryShapes(r.Context(), sc, window, q)
		}
		if err != nil {
			h.serverError(w, err)
			return
		}
		data["Total"] = total
		if window.Recent > 0 {
			data["TablesFrom"] = window.RoutesFrom(time.Now())
		}
	}
	h.render(w, http.StatusOK, "queries", "", h.newPage(r, "Queries", "queries", data))
}

func (h *Handler) queryPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		h.notFound(w, r)
		return
	}
	shape, err := h.store.QueryShape(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	sc, names, _, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	sc.ProjectID = shape.ProjectID // a shape belongs to one project
	policy, err := h.retention(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseQueryForm(r, id)
	page, err := h.store.QuerySamples(r.Context(), store.QuerySampleFilter{
		TelemetryScope: sc, Shape: id, Window: form.Range.Window, Kind: form.Kind, Page: form.Page,
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	data := map[string]any{
		"Form":        form,
		"Shape":       shape,
		"Page":        page,
		"First":       (page.Page-1)*page.PerPage + 1,
		"Last":        (page.Page-1)*page.PerPage + len(page.Samples),
		"Other":       store.QueryOther,
		"ShapeCap":    store.QueryShapeCap,
		"SampleCap":   store.QueryShapeSampleCap,
		"ShortHours":  policy.ShortHours,
		"ProjectName": names[shape.ProjectID],
		"Env":         sc.Environment,
	}
	// Filter changes swap only the results; the browser URL follows (hx-push-url).
	if isHTMX(r) && r.Header.Get("HX-Target") == "sample-results" {
		h.render(w, http.StatusOK, "query", "query_samples", h.newPage(r, "Query", "queries", data))
		return
	}
	if _, err := h.queryOverview(r, sc, form, data); err != nil {
		h.serverError(w, err)
		return
	}
	if data["Repeated"], data["MaxRepeats"], err = h.store.QueryRepeats(r.Context(), sc, form.Range.Window, id); err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "query", "", h.newPage(r, "Query", "queries", data))
}

// ---- charts ----

// newQueryCountChart stacks a trend's queries, with those over 100 ms on top.
func newQueryCountChart(label string, trend []store.QueryPoint, scale chartScale) BarChart {
	steps := make([]chartStep, len(trend))
	for i, p := range trend {
		slow := p.Over100ms()
		steps[i] = chartStep{p.At, []int64{p.Queries - slow, slow}}
	}
	c := newStackedChart(label, steps, []Series{
		{Name: "Up to 100 ms", Class: "status-success"}, {Name: "Over 100 ms", Class: "status-client"},
	}, requestChartW, requestChartH, scale)
	c.HideLegend = true // the card's heading is one
	return c
}

func newQueryDurationChart(label string, trend []store.QueryPoint, scale chartScale) BarChart {
	points := make([]durationPoint, len(trend))
	for i, p := range trend {
		points[i] = durationPoint{At: p.At, Avg: p.AvgUs(), P95: p.P95Us(), Any: p.Queries > 0}
	}
	return newDurationChart(label, points, scale, microsText, "µs", "No queries")
}
