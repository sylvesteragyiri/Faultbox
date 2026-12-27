package dashboard

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The Requests pages (M10): the requests the monitored apps answer, per
// route, and one route with its examples. The charts of the last hour and
// day come from the whole app's totals per minute. Routes are totalled per
// day, so their table says which days it covers.

// requestRange is one choice of the pages' time range.
type requestRange struct {
	Value  string // in the URL
	Label  string // on the control
	Text   string // in a sentence: "in the last 24 hours"
	Per    string // what one step of the charts covers
	Window store.RequestWindow
	scale  chartScale
}

// requestRanges lists the choices. The last one is the default.
var requestRanges = []requestRange{
	{"1h", "1 hour", "hour", "minute", store.RequestWindow{Recent: time.Hour}, everyScale(minuteScale, 10)},
	{"24h", "24 hours", "24 hours", "30 minutes", store.RequestWindow{Recent: 24 * time.Hour}, everyScale(minuteScale, 12)},
	{"7d", "7 days", "7 days", "day", store.RequestWindow{Days: 7}, everyScale(dayScale, 2)},
	{"14d", "14 days", "14 days", "day", store.RequestWindow{Days: 14}, dayScale},
	{"30d", "30 days", "30 days", "day", store.RequestWindow{Days: 30}, dayScale},
}

func everyScale(s chartScale, every int) chartScale { s.every = every; return s }

const (
	requestsPath     = "/requests"
	requestRoutePath = "/requests/route"
	maxRequestRoute  = 255 // bytes
)

// requestColumns are the routes table's columns. The most failures come first
// until another one is chosen.
var requestColumns = []sortColumn{
	{Sort: store.SortMethod, Label: "Method", Text: true},
	{Sort: store.SortRoute, Label: "Path", Text: true},
	{Sort: store.SortOK, Label: "1/2/3xx", Class: "num wide-col"},
	{Sort: store.SortClientError, Label: "4xx", Class: "num wide-col"},
	{Sort: store.SortFailing, Label: "5xx", Class: "num"},
	{Sort: store.SortBusiest, Label: "Total", Class: "num hide-sm"},
	{Sort: store.SortSlowest, Label: "Avg", Class: "num hide-sm"},
	{Sort: store.SortP95, Label: "p95", Class: "num", Title: "Approximate"},
}

// requestForm is the state of both pages, from the query string: the time
// range, the routes table's search, order and page, and one route's examples.
type requestForm struct {
	Route store.RequestRoute // zero on the page of all routes
	Range requestRange
	Q     string
	Kind  string // one of store.RequestKinds or ""
	Page  int
	sortOrder
}

func parseRequestForm(r *http.Request, route store.RequestRoute) requestForm {
	q := r.URL.Query()
	f := requestForm{
		Route: route, Range: requestRanges[len(requestRanges)-1],
		Q: searchText(q.Get("q")), Kind: q.Get("kind"),
		sortOrder: parseSortOrder(q, requestColumns, store.SortFailing),
	}
	for _, rg := range f.Ranges() {
		if rg.Value == q.Get("range") {
			f.Range = rg
		}
	}
	if !slices.Contains(store.RequestKinds, f.Kind) {
		f.Kind = ""
	}
	f.Page, _ = strconv.Atoi(q.Get("page"))
	f.Page = max(1, min(f.Page, store.MaxIssuePage))
	return f
}

// Path is the page's address without its state.
func (f requestForm) Path() string {
	if f.Route.Route != "" {
		return requestRoutePath
	}
	return requestsPath
}

// url encodes the form, leaving out defaults so URLs stay short.
func (f requestForm) url() string {
	v := url.Values{}
	for k, val := range f.Hidden() {
		v.Set(k, val)
	}
	switch {
	case f.Route.Route == "" && f.Q != "":
		v.Set("q", f.Q)
	case f.Route.Route != "" && f.Kind != "":
		v.Set("kind", f.Kind)
	}
	if f.Page > 1 {
		v.Set("page", strconv.Itoa(f.Page))
	}
	if enc := v.Encode(); enc != "" {
		return f.Path() + "?" + enc
	}
	return f.Path()
}

// Hidden lists the state the search and filter forms must carry along.
func (f requestForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Route.Route != "" {
		out["route"] = f.Route.Route
		if f.Route.Method != "" {
			out["method"] = f.Route.Method
		}
	} else {
		f.addTo(out, requestColumns, store.SortFailing)
	}
	if !f.Longest() {
		out["range"] = f.Range.Value
	}
	return out
}

// Ranges lists the time ranges. One route only has totals per day.
func (f requestForm) Ranges() []requestRange {
	if f.Route.Route == "" {
		return requestRanges
	}
	return slices.DeleteFunc(slices.Clone(requestRanges), func(rg requestRange) bool { return rg.Window.Recent > 0 })
}

// RangeURL changes the time range.
func (f requestForm) RangeURL(rg requestRange) string { f.Range, f.Page = rg, 1; return f.url() }

// LongestURL shows the longest range, for a page with nothing in this one.
func (f requestForm) LongestURL() string { return f.RangeURL(requestRanges[len(requestRanges)-1]) }

// Longest reports whether the longest range is selected.
func (f requestForm) Longest() bool {
	return f.Range.Value == requestRanges[len(requestRanges)-1].Value
}

// RouteURL opens one route, over the same range if it is one of days.
func (f requestForm) RouteURL(route store.RequestRoute) string {
	to := requestForm{Route: route, Range: f.Range}
	if f.Range.Window.Recent > 0 {
		to.Range = requestRanges[len(requestRanges)-1]
	}
	return to.url()
}

// ListURL goes back to every route over the same range.
func (f requestForm) ListURL() string { return requestForm{Range: f.Range}.url() }

// PageURL links to another page of the same routes or examples.
func (f requestForm) PageURL(page int) string { f.Page = page; return f.url() }

// ClearURL drops the examples' filter.
func (f requestForm) ClearURL() string { return f.RouteURL(f.Route) }

// Columns lists the routes table's columns.
func (f requestForm) Columns() []sortColumn { return requestColumns }

// SortURL orders the table by a column, or reverses it if it already is, from
// the first page.
func (f requestForm) SortURL(c sortColumn) string {
	f.sortOrder, f.Page = f.by(c), 1
	return f.url()
}

// requestOverview loads what both pages show above their table.
func (h *Handler) requestOverview(r *http.Request, sc store.TelemetryScope, form requestForm, data map[string]any) (store.RequestCounts, error) {
	summary, trend, err := h.store.RequestOverview(r.Context(), sc, form.Range.Window, form.Route)
	if err != nil {
		return summary, err
	}
	data["Summary"] = summary
	if summary.Requests() > 0 {
		title := " per " + form.Range.Per + ", last " + form.Range.Text
		data["StatusChart"] = newRequestStatusChart("Requests"+title, trend, requestChartW, form.Range.scale)
		data["DurationChart"] = newRequestDurationChart("Request duration"+title, trend, form.Range.scale)
	}
	return summary, nil
}

func (h *Handler) requestsPage(w http.ResponseWriter, r *http.Request) {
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
	form := parseRequestForm(r, store.RequestRoute{})
	data := map[string]any{
		"Form":       form,
		"Limit":      statsLimit,
		"NotFound":   store.RequestNotFound,
		"Other":      store.RequestOther,
		"RouteCap":   store.RequestRouteCap,
		"ShortHours": policy.ShortHours,
		"ScopeName":  names[sc.ProjectID],
		"Env":        sc.Environment,
	}
	summary, err := h.requestOverview(r, sc, form, data)
	if err != nil {
		h.serverError(w, err)
		return
	}
	if summary.Requests() > 0 {
		list := store.StatsQuery{Search: form.Q, Sort: form.Sort, Asc: form.Asc, Limit: statsLimit, Offset: (form.Page - 1) * statsLimit}
		routes, total, err := h.store.RequestRoutes(r.Context(), sc, form.Range.Window, list)
		if err == nil && len(routes) == 0 && form.Page > 1 { // an old link to a page that is gone
			form.Page, list.Offset = 1, 0
			data["Form"] = form
			routes, total, err = h.store.RequestRoutes(r.Context(), sc, form.Range.Window, list)
		}
		if err != nil {
			h.serverError(w, err)
			return
		}
		data["Routes"], data["RouteCount"] = routes, total
		data["First"], data["Last"] = list.Offset+1, list.Offset+len(routes)
		if form.Range.Window.Recent > 0 {
			data["RoutesFrom"] = form.Range.Window.RoutesFrom(time.Now())
		}
	}
	h.render(w, http.StatusOK, "requests", "", h.newPage(r, "Requests", "requests", data))
}

// requestSampleRow is one example with its project's name.
type requestSampleRow struct {
	store.RequestSample
	ProjectName string
}

func (h *Handler) requestRoute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	route := store.RequestRoute{Method: q.Get("method"), Route: q.Get("route")}
	if route.Route == "" || len(route.Route) > maxRequestRoute || len(route.Method) > 16 {
		h.notFound(w, r)
		return
	}
	form := parseRequestForm(r, route)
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
	page, err := h.store.RequestSamples(r.Context(), store.RequestSampleFilter{
		TelemetryScope: sc, RequestRoute: route, Window: form.Range.Window, Kind: form.Kind, Page: form.Page,
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	rows := make([]requestSampleRow, len(page.Samples))
	for i, s := range page.Samples {
		rows[i] = requestSampleRow{RequestSample: s, ProjectName: names[s.ProjectID]}
	}
	data := map[string]any{
		"Form":       form,
		"Samples":    rows,
		"Page":       page,
		"First":      (page.Page-1)*page.PerPage + 1,
		"Last":       (page.Page-1)*page.PerPage + len(page.Samples),
		"NotFound":   store.RequestNotFound,
		"Other":      store.RequestOther,
		"RouteCap":   store.RequestRouteCap,
		"SampleCap":  store.RequestRouteSampleCap,
		"ShortHours": policy.ShortHours,
		"ScopeName":  names[sc.ProjectID],
		"Env":        sc.Environment,
	}
	title := route.Route
	if route.Method != "" {
		title = route.Method + " " + title
	}
	// Filter changes swap only the results; the browser URL follows (hx-push-url).
	if isHTMX(r) && r.Header.Get("HX-Target") == "sample-results" {
		h.render(w, http.StatusOK, "request_route", "request_samples", h.newPage(r, title, "requests", data))
		return
	}
	if _, err := h.requestOverview(r, sc, form, data); err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "request_route", "", h.newPage(r, title, "requests", data))
}

// ---- charts ----

const (
	requestChartW = 520.0
	requestChartH = 180.0
)

// newRequestStatusChart stacks a trend's requests by status class.
func newRequestStatusChart(label string, trend []store.RequestPoint, width float64, scale chartScale) BarChart {
	steps := make([]chartStep, len(trend))
	for i, p := range trend {
		steps[i] = chartStep{p.At, []int64{p.OK, p.ClientError, p.ServerError}}
	}
	c := newStackedChart(label, steps, []Series{
		{Name: "1/2/3xx", Class: "status-success"}, {Name: "4xx", Class: "status-client"}, {Name: "5xx", Class: "status-failure"},
	}, width, requestChartH, scale)
	c.HideLegend = true // the card's heading is one
	return c
}

// newRequestDurationChart draws a trend's average and p95 duration as two
// lines, with a gap where there were no requests.
func newRequestDurationChart(label string, trend []store.RequestPoint, scale chartScale) BarChart {
	points := make([]durationPoint, len(trend))
	for i, p := range trend {
		points[i] = durationPoint{At: p.At, Avg: p.AvgMs(), P95: p.P95Ms(), Any: p.Requests() > 0}
	}
	return newDurationChart(label, points, requestChartW, scale, durationText, "ms", "No requests")
}

// durationPoint is one step of a duration chart.
type durationPoint struct {
	At       time.Time
	Avg, P95 int64
	Any      bool // false leaves a gap
}

// newDurationChart draws an average and p95 duration as two lines. text
// formats a duration, unit names it in the table view, and none is the tooltip
// of a step without any.
func newDurationChart(label string, trend []durationPoint, width float64, scale chartScale, text func(int64) string, unit, none string) BarChart {
	var top int64
	steps := make([]chartStep, len(trend))
	for i, p := range trend {
		steps[i] = chartStep{At: p.At}
		top = max(top, p.Avg, p.P95)
	}
	c := newStackedChart(label, steps, nil, width, requestChartH, scale)
	c.Series = []Series{{Name: "Average (" + unit + ")", Class: "series-1"}, {Name: "p95 (" + unit + ")", Class: "series-2"}}
	c.HideLegend, c.Empty = true, top == 0
	top, step := niceScale(top)
	c.Ticks = nil
	y := func(ms int64) float64 { return round1(c.PlotBottom - float64(ms)/float64(top)*c.PlotH) }
	for v := int64(0); v <= top; v += step {
		c.Ticks = append(c.Ticks, Tick{Y: y(v), Label: text(v)})
	}
	lines := []ChartLine{{Class: "series-1"}, {Class: "series-2"}}
	open := false // whether the previous step had any
	for i, p := range trend {
		values := []int64{p.Avg, p.P95}
		c.Rows[i].Values = values
		if !p.Any {
			c.Bars[i].Tip = p.At.Format(scale.tip) + " · " + none
			open = false
			continue
		}
		c.Bars[i].Tip = fmt.Sprintf("%s · Average: %s · p95: %s", p.At.Format(scale.tip), text(values[0]), text(values[1]))
		x := round1(c.Bars[i].HitX + c.Bars[i].HitW/2)
		for j := range lines {
			lines[j].add(x, y(values[j]), open)
		}
		open = true
	}
	c.Lines = lines
	return c
}
