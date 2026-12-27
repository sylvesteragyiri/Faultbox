package dashboard

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The Outgoing pages: the calls the monitored apps make to other services,
// per host, and one host with its recent slow and failed calls. The last
// hour and day come from the 5-minute totals, so an outage shows while it
// happens; longer ranges come from the daily totals.

// outgoingRange is one choice of the pages' time range.
type outgoingRange struct {
	Value  string // in the URL
	Label  string // on the control
	Text   string // in a sentence: "in the last 24 hours"
	Per    string // what one bar of the charts covers
	Window store.OutgoingWindow
	scale  chartScale
}

// outgoingRanges lists the choices. The last one is the default.
var outgoingRanges = []outgoingRange{
	{"1h", "1 hour", "hour", "5 minutes", store.OutgoingWindow{Recent: time.Hour}, minuteScale},
	{"24h", "24 hours", "24 hours", "hour", store.OutgoingWindow{Recent: 24 * time.Hour}, hourScale},
	{"7d", "7 days", "7 days", "day", store.OutgoingWindow{Days: 7}, dayScale},
	{"14d", "14 days", "14 days", "day", store.OutgoingWindow{Days: 14}, dayScale},
	{"30d", "30 days", "30 days", "day", store.OutgoingWindow{Days: 30}, dayScale},
}

// outgoingColumns are the hosts table's columns. The most failures come first
// until another one is chosen.
var outgoingColumns = []sortColumn{
	{Sort: store.SortHost, Label: "Host", Text: true},
	{Sort: store.SortBusiest, Label: "Calls", Class: "num"},
	{Sort: store.SortClientError, Label: "4xx", Class: "num wide-col", Title: "Answers from 400 to 499, except 429"},
	{Sort: store.SortRateLimited, Label: "429", Class: "num wide-col", Title: "Rate limited"},
	{Sort: store.SortTimeouts, Label: "Timeouts", Class: "num wide-col", Title: "Also counted as failed"},
	{Sort: store.SortFailing, Label: "Failed", Class: "num", Title: "Server errors, timeouts and failed connections"},
	{Sort: store.SortRate, Label: "Failure rate", Class: "num hide-sm"},
	{Sort: store.SortP95, Label: "p95", Class: "num", Title: "Approximate"},
	{Sort: store.SortMax, Label: "Slowest", Class: "num hide-sm"},
}

const (
	outgoingPath    = "/outgoing"
	maxOutgoingHost = 255 // bytes
)

// outgoingForm is the state of both pages, from the query string: the time
// range, the host table's search, order and page, and one host's sample filters.
type outgoingForm struct {
	Host    string // "" on the page of all hosts
	Range   outgoingRange
	Q       string
	Kind    string // store.OutgoingKindFailed, store.OutgoingKindSlow or ""
	Outcome string
	Page    int
	sortOrder
}

func parseOutgoingForm(r *http.Request) outgoingForm {
	q := r.URL.Query()
	f := outgoingForm{
		Host:      r.PathValue("host"),
		Range:     outgoingRanges[len(outgoingRanges)-1],
		Q:         searchText(q.Get("q")),
		Kind:      q.Get("kind"),
		Outcome:   q.Get("outcome"),
		sortOrder: parseSortOrder(q, outgoingColumns, store.SortFailing),
	}
	for _, rg := range outgoingRanges {
		if rg.Value == q.Get("range") {
			f.Range = rg
		}
	}
	if f.Kind != store.OutgoingKindFailed && f.Kind != store.OutgoingKindSlow {
		f.Kind = ""
	}
	if !slices.Contains(store.OutgoingOutcomes, f.Outcome) {
		f.Outcome = ""
	}
	f.Page = parsePage(q)
	return f
}

// Path is the page's address without its state.
func (f outgoingForm) Path() string {
	if f.Host != "" {
		return outgoingPath + "/" + url.PathEscape(f.Host)
	}
	return outgoingPath
}

// url encodes the form, leaving out defaults so URLs stay short.
func (f outgoingForm) url() string {
	v := url.Values{}
	for k, val := range f.Hidden() {
		v.Set(k, val)
	}
	if f.Host == "" {
		if f.Q != "" {
			v.Set("q", f.Q)
		}
	} else {
		if f.Kind != "" {
			v.Set("kind", f.Kind)
		}
		if f.Outcome != "" {
			v.Set("outcome", f.Outcome)
		}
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
func (f outgoingForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Host == "" {
		f.addTo(out, outgoingColumns, store.SortFailing)
	}
	if !f.Longest() {
		out["range"] = f.Range.Value
	}
	return out
}

// Ranges lists the time ranges; RangeURL changes to one.
func (f outgoingForm) Ranges() []outgoingRange { return outgoingRanges }

// RangeURL changes the time range.
func (f outgoingForm) RangeURL(rg outgoingRange) string { f.Range, f.Page = rg, 1; return f.url() }

// LongestURL shows the longest range, for a page with nothing in this one.
func (f outgoingForm) LongestURL() string {
	return f.RangeURL(outgoingRanges[len(outgoingRanges)-1])
}

// Longest reports whether the longest range is selected.
func (f outgoingForm) Longest() bool {
	return f.Range.Value == outgoingRanges[len(outgoingRanges)-1].Value
}

// HostURL opens one host over the same range.
func (f outgoingForm) HostURL(host string) string {
	return outgoingForm{Host: host, Range: f.Range}.url()
}

// ListURL goes back to every host over the same range.
func (f outgoingForm) ListURL() string { return outgoingForm{Range: f.Range}.url() }

// PageURL links to another page of the same hosts or samples.
func (f outgoingForm) PageURL(page int) string { f.Page = page; return f.url() }

// Filtered reports whether a sample filter is applied.
func (f outgoingForm) Filtered() bool { return f.Kind != "" || f.Outcome != "" }

// ClearURL drops the sample filters.
func (f outgoingForm) ClearURL() string { return f.HostURL(f.Host) }

// Columns lists the hosts table's columns.
func (f outgoingForm) Columns() []sortColumn { return outgoingColumns }

// SortURL orders the table by a column, or reverses it if it already is, from
// the first page.
func (f outgoingForm) SortURL(c sortColumn) string {
	f.sortOrder, f.Page = f.by(c), 1
	return f.url()
}

// outgoingOverview loads what both pages show above their table.
func (h *Handler) outgoingOverview(r *http.Request, sc store.TelemetryScope, form outgoingForm, data map[string]any) (store.OutgoingTotals, error) {
	summary, trend, err := h.store.OutgoingOverview(r.Context(), sc, form.Range.Window, form.Host)
	if err != nil {
		return summary, err
	}
	data["Summary"] = summary
	if summary.Calls > 0 {
		title := " per " + form.Range.Per + ", last " + form.Range.Text
		if form.Host != "" {
			title += ", " + form.Host
		}
		data["CallsChart"], data["RateChart"], data["DurationChart"] = newOutgoingCharts(title, trend, form.Range.scale)
	}
	return summary, nil
}

// newOutgoingCharts draws how a trend's calls ended, the share that failed
// and how long they took.
func newOutgoingCharts(title string, trend []store.OutgoingPoint, scale chartScale) (calls, rate, duration BarChart) {
	steps, failed, points := make([]chartStep, len(trend)), make([]store.DayCount, len(trend)), make([]durationPoint, len(trend))
	for i, p := range trend {
		steps[i] = chartStep{p.At, []int64{p.OK, p.ClientError, p.RateLimited, p.Failures()}}
		failed[i] = store.DayCount{Day: p.At, Errors: p.Calls - p.Failures(), QueueFailures: p.Failures()}
		points[i] = durationPoint{At: p.At, Avg: p.AvgMs(), P95: p.P95Ms(), Any: p.Calls > 0}
	}
	calls = newStackedChart("Outgoing calls"+title, steps, []Series{
		{Name: "OK", Class: "status-success"}, {Name: "4xx", Class: "status-client"}, {Name: "429", Class: "status-client"}, {Name: "Failed", Class: "status-failure"},
	}, jobChartW, requestChartH, scale)
	calls.HideLegend = true // the card's heading is one
	return calls, newFailureRateChart("Outgoing calls, failure rate"+title, failed, scale, "Calls", "No calls"),
		newDurationChart("Outgoing call duration"+title, points, jobChartW, scale, durationText, "ms", "No calls")
}

func (h *Handler) outgoingPage(w http.ResponseWriter, r *http.Request) {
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
	form := parseOutgoingForm(r)
	data := map[string]any{
		"Form":       form,
		"OtherHost":  store.OutgoingOtherHost,
		"HostCap":    store.OutgoingHostCap,
		"ShortHours": policy.ShortHours,
		"ScopeName":  names[sc.ProjectID],
		"Env":        sc.Environment,
	}
	summary, err := h.outgoingOverview(r, sc, form, data)
	if err != nil {
		h.serverError(w, err)
		return
	}
	if summary.Calls > 0 {
		hosts, pager, err := loadPage(&form.Page, store.StatsQuery{Search: form.Q, Sort: form.Sort, Asc: form.Asc, Limit: statsLimit},
			func(q store.StatsQuery) ([]store.OutgoingHostStat, int, error) {
				return h.store.OutgoingHosts(r.Context(), sc, form.Range.Window, q)
			})
		if err != nil {
			h.serverError(w, err)
			return
		}
		data["Form"], data["Hosts"], data["Total"], data["Pager"] = form, hosts, pager.Total, pager
	}
	h.render(w, http.StatusOK, "outgoing", "", h.newPage(r, "Outgoing", "outgoing", data))
}

// outgoingSampleRow is one sampled call with its project's name.
type outgoingSampleRow struct {
	store.OutgoingSample
	ProjectName string
}

func (h *Handler) outgoingHost(w http.ResponseWriter, r *http.Request) {
	form := parseOutgoingForm(r)
	if len(form.Host) > maxOutgoingHost {
		h.notFound(w, r)
		return
	}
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
	page, err := h.store.OutgoingSamples(r.Context(), store.OutgoingSampleFilter{
		TelemetryScope: sc, Window: form.Range.Window, Host: form.Host, Kind: form.Kind, Outcome: form.Outcome, Page: form.Page,
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	rows := make([]outgoingSampleRow, len(page.Samples))
	for i, c := range page.Samples {
		rows[i] = outgoingSampleRow{OutgoingSample: c, ProjectName: names[c.ProjectID]}
	}
	data := map[string]any{
		"Form":       form,
		"Samples":    rows,
		"Page":       page,
		"First":      (page.Page-1)*page.PerPage + 1,
		"Last":       (page.Page-1)*page.PerPage + len(page.Samples),
		"Outcomes":   store.OutgoingOutcomes,
		"OtherHost":  store.OutgoingOtherHost,
		"HostCap":    store.OutgoingHostCap,
		"SampleCap":  store.OutgoingSampleCap,
		"ShortHours": policy.ShortHours,
		"ScopeName":  names[sc.ProjectID],
		"Env":        sc.Environment,
	}
	// Filter changes swap only the results; the browser URL follows (hx-push-url).
	if isHTMX(r) && r.Header.Get("HX-Target") == "sample-results" {
		h.render(w, http.StatusOK, "outgoing_host", "sample_results", h.newPage(r, form.Host, "outgoing", data))
		return
	}
	if _, err := h.outgoingOverview(r, sc, form, data); err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "outgoing_host", "", h.newPage(r, form.Host, "outgoing", data))
}
