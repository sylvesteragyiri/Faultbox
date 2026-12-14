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

var outgoingSorts = []choice{
	{string(store.SortFailing), "Failing"}, {string(store.SortRate), "Failure rate"},
	{string(store.SortBusiest), "Busiest"}, {string(store.SortSlowest), "Slowest"},
}

const (
	outgoingPath    = "/outgoing"
	maxOutgoingHost = 255 // bytes
)

// outgoingForm is the state of both pages, from the query string: the time
// range, the host table's search and order, and one host's sample filters.
type outgoingForm struct {
	Host    string // "" on the page of all hosts
	Range   outgoingRange
	Q       string
	Sort    string
	Kind    string // store.OutgoingKindFailed, store.OutgoingKindSlow or ""
	Outcome string
	Page    int
}

func parseOutgoingForm(r *http.Request) outgoingForm {
	q := r.URL.Query()
	f := outgoingForm{
		Host:    r.PathValue("host"),
		Range:   outgoingRanges[len(outgoingRanges)-1],
		Q:       searchText(q.Get("q")),
		Sort:    sortValue(q.Get("sort"), outgoingSorts),
		Kind:    q.Get("kind"),
		Outcome: q.Get("outcome"),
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
	f.Page, _ = strconv.Atoi(q.Get("page"))
	f.Page = max(1, f.Page)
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
		if f.Sort != "" && f.Sort != outgoingSorts[0].Value {
			v.Set("sort", f.Sort)
		}
	} else {
		if f.Kind != "" {
			v.Set("kind", f.Kind)
		}
		if f.Outcome != "" {
			v.Set("outcome", f.Outcome)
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
func (f outgoingForm) Hidden() map[string]string {
	if f.Range.Value == outgoingRanges[len(outgoingRanges)-1].Value {
		return nil
	}
	return map[string]string{"range": f.Range.Value}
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
func (f outgoingForm) Longest() bool { return f.Hidden() == nil }

// HostURL opens one host over the same range.
func (f outgoingForm) HostURL(host string) string {
	return outgoingForm{Host: host, Range: f.Range}.url()
}

// ListURL goes back to every host over the same range.
func (f outgoingForm) ListURL() string { return outgoingForm{Range: f.Range}.url() }

// PageURL links to another page of the same samples.
func (f outgoingForm) PageURL(page int) string { f.Page = page; return f.url() }

// Filtered reports whether a sample filter is applied.
func (f outgoingForm) Filtered() bool { return f.Kind != "" || f.Outcome != "" }

// ClearURL drops the sample filters.
func (f outgoingForm) ClearURL() string { return f.HostURL(f.Host) }

// Sorts lists the host table's orders.
func (f outgoingForm) Sorts() []choice { return outgoingSorts }

// outgoingOverview loads what both pages show above their table.
func (h *Handler) outgoingOverview(r *http.Request, sc store.TelemetryScope, form outgoingForm) (store.OutgoingTotals, [2]BarChart, error) {
	summary, trend, err := h.store.OutgoingOverview(r.Context(), sc, form.Range.Window, form.Host)
	if err != nil || summary.Calls == 0 {
		return summary, [2]BarChart{}, err
	}
	title := "Outgoing calls per " + form.Range.Per + ", last " + form.Range.Text
	if form.Host != "" {
		title += ", " + form.Host
	}
	return summary, newScaledPairCharts(title, trend, "Calls", "Failed", form.Range.scale), nil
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
	summary, charts, err := h.outgoingOverview(r, sc, form)
	if err != nil {
		h.serverError(w, err)
		return
	}
	var hosts []store.OutgoingHostStat
	if summary.Calls > 0 {
		hosts, err = h.store.OutgoingHosts(r.Context(), sc, form.Range.Window,
			store.StatsQuery{Search: form.Q, Sort: store.StatsSort(form.Sort), Limit: statsLimit})
		if err != nil {
			h.serverError(w, err)
			return
		}
	}
	h.render(w, http.StatusOK, "outgoing", "", h.newPage(r, "Outgoing", "outgoing", map[string]any{
		"Form":       form,
		"Summary":    summary,
		"Charts":     charts,
		"Hosts":      hosts,
		"Limit":      statsLimit,
		"OtherHost":  store.OutgoingOtherHost,
		"HostCap":    store.OutgoingHostCap,
		"ShortHours": policy.ShortHours,
		"ScopeName":  names[sc.ProjectID],
		"Env":        sc.Environment,
	}))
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
	if data["Summary"], data["Charts"], err = h.outgoingOverview(r, sc, form); err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "outgoing_host", "", h.newPage(r, form.Host, "outgoing", data))
}
