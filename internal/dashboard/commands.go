package dashboard

import (
	"fmt"
	"net/http"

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
	form := parseTableForm(r, "/commands", days, commandColumns, runsFailed, runsAll)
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
func (h *Handler) commandLists(r *http.Request, sc store.TelemetryScope, form tableForm, data map[string]any) error {
	ctx := r.Context()
	trend, err := h.store.CommandTrend(ctx, sc, form.Days)
	if err != nil {
		return err
	}
	title := fmt.Sprintf(" per day, last %d days", form.Days)
	data["RunsChart"] = newCommandRunsChart("Command runs"+title, trend)
	data["DurationChart"] = newCommandDurationChart("Average command duration"+title, trend)
	stats, pager, err := loadPage(&form.Page, form.query(statsLimit), func(q store.StatsQuery) ([]store.CommandStat, int, error) {
		return h.store.CommandStats(ctx, sc, form.Days, q)
	})
	if err != nil {
		return err
	}
	data["Form"], data["Stats"], data["Total"], data["Pager"] = form, stats, pager.Total, pager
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
