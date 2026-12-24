package dashboard

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// commandColumns are the commands table's columns. The most failures come
// first until another one is chosen.
var commandColumns = []sortColumn{
	{Sort: store.SortCommand, Label: "Command", Text: true},
	{Sort: store.SortBusiest, Label: "Runs", Class: "num"},
	{Sort: store.SortFailing, Label: "Failed", Class: "num", Title: "Exit code other than 0"},
	{Sort: store.SortTotal, Label: "Total time", Class: "num wide-col"},
	{Sort: store.SortSlowest, Label: "Avg", Class: "num hide-sm"},
	{Sort: store.SortMax, Label: "Slowest", Class: "num"},
	{Sort: store.SortLastRun, Label: "Last run", Class: "hide-sm"},
}

// commandForm is the page's state, from the query string: the time range, the
// table's search and order, and the list below it.
type commandForm struct {
	Days int // 7, 14 or 30
	Q    string
	Runs string // "" for failure reasons, runsFailed or runsAll
	sortOrder
}

func parseCommandForm(r *http.Request, days int) commandForm {
	q := r.URL.Query()
	f := commandForm{Days: days, Q: searchText(q.Get("q")), sortOrder: parseSortOrder(q, commandColumns, store.SortFailing)}
	if runs := q.Get("runs"); slices.Contains([]string{runsFailed, runsAll}, runs) {
		f.Runs = runs
	}
	return f
}

// Path is the page's address without its state.
func (f commandForm) Path() string { return "/commands" }

// url encodes the form, leaving out defaults so URLs stay short.
func (f commandForm) url() string {
	v := url.Values{}
	for k, val := range f.Hidden() {
		v.Set(k, val)
	}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	if enc := v.Encode(); enc != "" {
		return f.Path() + "?" + enc
	}
	return f.Path()
}

// Hidden lists the state the search form must carry along.
func (f commandForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Days != 30 {
		out["range"] = strconv.Itoa(f.Days) + "d"
	}
	if f.Runs != "" {
		out["runs"] = f.Runs
	}
	f.addTo(out, commandColumns, store.SortFailing)
	return out
}

// RangeURL changes the time range.
func (f commandForm) RangeURL(days int) string { f.Days = days; return f.url() }

// RunsURL switches the list of runs and scrolls to it.
func (f commandForm) RunsURL(runs string) string { f.Runs = runs; return f.url() + "#runs" }

// Columns lists the table's columns.
func (f commandForm) Columns() []sortColumn { return commandColumns }

// SortURL orders the table by a column, or reverses it if it already is.
func (f commandForm) SortURL(c sortColumn) string { f.sortOrder = f.by(c); return f.url() }

func (h *Handler) commands(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, names, days, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	summary, err := h.store.CommandSummary(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseCommandForm(r, days)
	data := map[string]any{
		"Form":      form,
		"Summary":   summary,
		"ListLimit": listLimit,
		"Names":     names,
		"ScopeName": names[sc.ProjectID],
		"Env":       sc.Environment,
	}
	if summary.Runs > 0 {
		if err := h.commandLists(r, sc, form, data); err != nil {
			h.serverError(w, err)
			return
		}
	}
	h.render(w, http.StatusOK, "commands", "", h.newPage(r, "Commands", "commands", data))
}

// commandLists loads the charts, the table and the runs of a page that has any.
func (h *Handler) commandLists(r *http.Request, sc store.TelemetryScope, form commandForm, data map[string]any) error {
	ctx := r.Context()
	trend, err := h.store.CommandTrend(ctx, sc, form.Days)
	if err != nil {
		return err
	}
	title := fmt.Sprintf(" per day, last %d days", form.Days)
	data["RunsChart"] = newCommandRunsChart("Command runs"+title, trend)
	data["DurationChart"] = newCommandDurationChart("Average command duration"+title, trend)
	data["Stats"], data["Total"], err = h.store.CommandStats(ctx, sc, form.Days,
		store.StatsQuery{Search: form.Q, Sort: form.Sort, Asc: form.Asc, Limit: statsLimit})
	if err != nil {
		return err
	}
	if form.Runs == "" {
		data["Reasons"], err = h.store.CommandFailureGroups(ctx, sc, form.Days, listLimit)
	} else {
		data["Runs"], err = h.store.RecentCommandRuns(ctx, sc, form.Runs == runsFailed, listLimit)
	}
	return err
}

func newCommandRunsChart(label string, trend []store.CommandDay) BarChart {
	steps := make([]chartStep, len(trend))
	for i, d := range trend {
		steps[i] = chartStep{d.Day, []int64{d.Runs - d.Failed, d.Failed}}
	}
	c := newStackedChart(label, steps, []Series{{Name: "Succeeded", Class: "status-success"}, {Name: "Failed", Class: "status-failure"}},
		requestChartW, requestChartH, dayScale)
	c.HideLegend = true // the card's heading is one
	return c
}

// newCommandDurationChart draws each day's average. The slowest run is only in
// the tooltip and the table: one long run would flatten the line.
func newCommandDurationChart(label string, trend []store.CommandDay) BarChart {
	points := make([]durationPoint, len(trend))
	for i, d := range trend {
		points[i] = durationPoint{At: d.Day, Avg: d.AvgMs(), Any: d.Runs > 0}
	}
	c := newDurationChart(label, points, requestChartW, dayScale, durationText, "ms", "No runs")
	c.Lines, c.Series[1].Name = c.Lines[:1], "Slowest (ms)"
	for i, d := range trend {
		c.Rows[i].Values[1] = d.MaxMs
		if d.Runs > 0 {
			c.Bars[i].Tip = fmt.Sprintf("%s · Average: %s · Slowest: %s", d.Day.Format(dayScale.tip), durationText(d.AvgMs()), durationText(d.MaxMs))
		}
	}
	return c
}
