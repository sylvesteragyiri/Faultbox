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

// The orders of the two tables; the first is the default.
var (
	querySorts       = []choice{{string(store.SortTime), "Most time"}, {string(store.SortSlowest), "Slowest"}, {string(store.SortBusiest), "Busiest"}, {string(store.SortRepeated), "Repeated"}}
	querySourceSorts = []choice{{string(store.SortQueries), "Most queries"}, {string(store.SortTime), "Most time"}, {string(store.SortBusiest), "Busiest"}}
)

// queryForm is the state of both pages, from the query string: the time
// range, the table shown with its search and order, and one shape's examples.
type queryForm struct {
	Shape int64 // 0 on the page of all queries
	Range requestRange
	View  string // "" for shapes, or queriesViewSources
	Q     string
	Sort  string
	Kind  string // one of store.QueryKinds or ""
	Page  int
}

func parseQueryForm(r *http.Request, shape int64) queryForm {
	q := r.URL.Query()
	f := queryForm{Shape: shape, Range: requestRanges[len(requestRanges)-1], Q: searchText(q.Get("q")), Kind: q.Get("kind")}
	if q.Get("view") == queriesViewSources {
		f.View = queriesViewSources
	}
	f.Sort = sortValue(q.Get("sort"), f.Sorts())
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
	if f.Shape == 0 {
		if f.Q != "" {
			v.Set("q", f.Q)
		}
		if f.Sort != "" && f.Sort != f.Sorts()[0].Value {
			v.Set("sort", f.Sort)
		}
	} else {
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
	if f.View != "" && f.Shape == 0 {
		out["view"] = f.View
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

// Sorts lists the shown table's orders.
func (f queryForm) Sorts() []choice {
	if f.View == queriesViewSources {
		return querySourceSorts
	}
	return querySorts
}

// queryOverview loads what both pages show above their tables.
func (h *Handler) queryOverview(r *http.Request, sc store.TelemetryScope, form queryForm, data map[string]any) (store.QueryCounts, error) {
	summary, trend, connections, err := h.store.QueryOverview(r.Context(), sc, form.Range.Window, form.Shape)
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
		window, q := form.Range.Window, store.StatsQuery{Search: form.Q, Sort: store.StatsSort(form.Sort), Limit: statsLimit}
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
