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

// The Octane page: the app's workers now, and what kept them busy or
// crashed them over a time range.

const (
	octanePath         = "/octane"
	octaneWorkerLimit  = 100
	octaneRequestLimit = 50
)

// octaneRanges lists the page's time ranges. The first one is the default:
// this page is mostly about now.
var octaneRanges = []outgoingRange{
	{"24h", "24 hours", "24 hours", "hour", store.OutgoingWindow{Recent: 24 * time.Hour}, hourScale},
	{"7d", "7 days", "7 days", "day", store.OutgoingWindow{Days: 7}, dayScale},
	{"30d", "30 days", "30 days", "day", store.OutgoingWindow{Days: 30}, dayScale},
}

// choice is one option of a filter.
type choice struct {
	Value string
	Label string
}

var octaneKinds = []choice{
	{"", "All"}, {store.OctaneKindRequests, "Requests"}, {store.OctaneKindStreams, "Streams"}, {store.OctaneKindCrashed, "Crashed"},
}

// octaneColumns are the workers table's columns. Busy workers come first
// until another one is chosen, and then the ones using most memory.
var octaneColumns = []sortColumn{
	{Sort: store.SortHost, Label: "Worker", Text: true},
	{Sort: store.SortState, Label: "State"},
	{Sort: store.SortBusiest, Label: "Requests", Class: "num hide-sm", Title: "Served since it started"},
	{Sort: store.SortMemory, Label: "Memory", Class: "num", Title: "After its last request"},
	{Label: "Last hour", Class: "wide-col", Title: "Its memory"},
	{Sort: store.SortStarted, Label: "Started", Class: "hide-sm"},
}

// octaneForm is the page's state, from the query string.
type octaneForm struct {
	Range outgoingRange
	Kind  string
	sortOrder
}

func parseOctaneForm(r *http.Request) octaneForm {
	q := r.URL.Query()
	f := octaneForm{Range: octaneRanges[0], Kind: q.Get("kind"), sortOrder: parseSortOrder(q, octaneColumns, store.SortState)}
	for _, rg := range octaneRanges {
		if rg.Value == q.Get("range") {
			f.Range = rg
		}
	}
	if !slices.ContainsFunc(octaneKinds, func(c choice) bool { return c.Value == f.Kind }) {
		f.Kind = ""
	}
	return f
}

func (f octaneForm) url() string {
	order := map[string]string{}
	f.addTo(order, octaneColumns, store.SortState)
	v := url.Values{}
	for name, value := range order {
		v.Set(name, value)
	}
	if f.Range.Value != octaneRanges[0].Value {
		v.Set("range", f.Range.Value)
	}
	if f.Kind != "" {
		v.Set("kind", f.Kind)
	}
	if enc := v.Encode(); enc != "" {
		return octanePath + "?" + enc
	}
	return octanePath
}

// Ranges lists the time ranges; RangeURL changes to one.
func (f octaneForm) Ranges() []outgoingRange { return octaneRanges }

// RangeURL changes the time range.
func (f octaneForm) RangeURL(rg outgoingRange) string { f.Range = rg; return f.url() }

// Kinds lists the request filters; KindURL changes to one.
func (f octaneForm) Kinds() []choice { return octaneKinds }

// KindURL changes the request filter and scrolls to the requests.
func (f octaneForm) KindURL(kind string) string { f.Kind = kind; return f.url() + "#runs" }

// Columns lists the workers table's columns.
func (f octaneForm) Columns() []sortColumn { return octaneColumns }

// SortURL orders the workers by a column, or reverses the order.
func (f octaneForm) SortURL(c sortColumn) string { f.sortOrder = f.by(c); return f.url() }

// octaneWorkerRow is one worker with what the table needs.
type octaneWorkerRow struct {
	store.OctaneWorker
	ProjectName string
	Spark       string
}

type octaneRequestRow struct {
	store.OctaneRequest
	ProjectName string
}

func (h *Handler) octanePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, names, _, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseOctaneForm(r)
	now, err := h.store.OctaneNow(ctx, sc)
	if err != nil {
		h.serverError(w, err)
		return
	}
	totals, trend, err := h.store.OctaneOverview(ctx, sc, form.Range.Window)
	if err != nil {
		h.serverError(w, err)
		return
	}
	data := map[string]any{
		"Form": form, "Now": now, "Totals": totals, "ScopeName": names[sc.ProjectID], "Env": sc.Environment,
		"Seen":         totals.Reports > 0 || !now.ReportedAt.IsZero(),
		"RequestLimit": octaneRequestLimit, "ManyProjects": sc.ProjectID == 0,
	}
	if data["Seen"] == true {
		workers, running, err := h.store.OctaneWorkers(ctx, sc, store.StatsQuery{Sort: form.Sort, Asc: form.Asc, Limit: octaneWorkerLimit})
		if err != nil {
			h.serverError(w, err)
			return
		}
		rows := make([]octaneWorkerRow, len(workers))
		for i, o := range workers {
			rows[i] = octaneWorkerRow{OctaneWorker: o, ProjectName: names[o.ProjectID]}
			if len(o.Trend) > 1 {
				rows[i].Spark = sparkline(o.Trend)
			}
		}
		requests, err := h.store.OctaneRequests(ctx, sc, form.Range.Window, form.Kind, octaneRequestLimit)
		if err != nil {
			h.serverError(w, err)
			return
		}
		list := make([]octaneRequestRow, len(requests))
		streams := false
		for i, q := range requests {
			list[i] = octaneRequestRow{OctaneRequest: q, ProjectName: names[q.ProjectID]}
			streams = streams || q.Stream
		}
		data["Workers"], data["Running"], data["Requests"], data["Streams"] = rows, running, list, streams
		title := " per " + form.Range.Per + ", last " + form.Range.Text
		data["BusyChart"], data["StuckChart"], data["MemoryChart"] = newOctaneCharts(title, trend, form.Range.scale)
	}
	h.render(w, http.StatusOK, "octane", "", h.newPage(r, "Octane", "octane", data))
}

// newOctaneCharts draws the most workers that were busy at once, the requests
// that got stuck or crashed a worker, and the most memory one worker used.
func newOctaneCharts(title string, trend []store.OctaneStep, scale chartScale) (busy, stuck, memory BarChart) {
	most, bad, points := make([]chartStep, len(trend)), make([]chartStep, len(trend)), make([]durationPoint, len(trend))
	for i, p := range trend {
		most[i] = chartStep{p.At, []int64{p.Busy, 0}}
		if p.Saturated > 0 {
			most[i].Values = []int64{0, p.Busy}
		}
		bad[i] = chartStep{p.At, []int64{p.Stuck, p.Crashes}}
		points[i] = durationPoint{At: p.At, P95: (p.MaxMemory + 1<<19) >> 20, Any: p.MaxMemory > 0}
	}
	busy = newStackedChart("Most busy Octane workers"+title, most,
		[]Series{{Name: "Busy workers", Class: "status-success"}, {Name: "Every worker busy", Class: "status-client"}}, jobChartW, requestChartH, scale)
	stuck = newStackedChart("Stuck requests and crashes"+title, bad,
		[]Series{{Name: "Stuck", Class: "status-client"}, {Name: "Crashes", Class: "status-failure"}}, jobChartW, requestChartH, scale)
	busy.HideLegend, stuck.HideLegend = true, true // the cards' headings are one
	// Few problems are the normal case, so these two don't say "No events".
	busy.Empty, stuck.Empty = false, false
	memory = newDurationChart("Most memory of one Octane worker"+title, points, jobChartW, scale,
		func(mib int64) string { return strconv.FormatInt(mib, 10) + " MiB" }, "MiB", "No reports")
	memory.Lines, memory.Empty = memory.Lines[1:], false
	memory.Lines[0].Class = "series-1"
	memory.Series = []Series{{Name: "Most memory (MiB)", Class: "series-1"}}

	busy.Series = []Series{{Name: "Busy"}, {Name: "Workers"}, {Name: "Minutes all busy"}}
	for i, p := range trend {
		at := p.At.Format(scale.tip) + " · "
		busy.Rows[i].Values = []int64{p.Busy, p.Workers, p.Saturated}
		memory.Rows[i].Values = []int64{points[i].P95}
		if p.Reports == 0 {
			busy.Bars[i].Tip, stuck.Bars[i].Tip = at+"No reports", at+"No reports"
			continue
		}
		busy.Bars[i].Tip = fmt.Sprintf("%s%d of %d busy on one host", at, p.Busy, p.Workers)
		if p.Saturated > 0 {
			busy.Bars[i].Tip += fmt.Sprintf(" · every worker busy for %d min", p.Saturated)
		}
		if points[i].Any {
			memory.Bars[i].Tip = at + humanBytes(p.MaxMemory)
		}
	}
	return busy, stuck, memory
}
