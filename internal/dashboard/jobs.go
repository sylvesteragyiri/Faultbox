package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The Jobs page (M10): every queue job the monitored apps run, successful
// ones included. The summary, chart and per-class table read the daily
// rollup; the recent-runs list reads queue_job_runs, where successful runs
// are kept only for the short-lived retention period. The queues table reads
// the last report about each queue (queuesizes.go in the store).

// runRanges are the recent-runs list's time filters.
var runRanges = map[string]time.Duration{
	"1h":  time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

// The Jobs page's tabs, below its charts: the per-class table, the attempts
// list, and what the queues and their workers look like now.
const (
	jobsViewClasses  = "jobs"
	jobsViewAttempts = "runs"
	jobsViewQueues   = "queues"
	jobsViewWorkers  = "workers"
)

// queueLimit is how many queues the Jobs page lists.
const queueLimit = 50

// jobColumns are the per-class table's columns. The most failures come first
// until another one is chosen.
var jobColumns = []sortColumn{
	{Sort: store.SortJob, Label: "Job", Text: true},
	{Sort: store.SortQueue, Label: "Queue", Class: "wide-col", Text: true},
	{Sort: store.SortBusiest, Label: "Runs", Class: "num"},
	{Sort: store.SortRetried, Label: "Retried", Class: "num wide-col"},
	{Sort: store.SortFailing, Label: "Failed", Class: "num", Title: "Failed or timed out"},
	{Sort: store.SortSlowest, Label: "Avg", Class: "num hide-sm"},
	{Sort: store.SortP95, Label: "p95", Class: "num", Title: "Approximate"},
	{Sort: store.SortP95Wait, Label: "p95 wait", Class: "num hide-sm", Title: "From dispatch to start, approximate"},
	{Sort: store.SortLastRun, Label: "Last run", Class: "wide-col"},
}

// jobRunForm is the Jobs page's state, from the query string: the summary
// window, the selected tab, and the attempts list's filters.
type jobRunForm struct {
	Days    int    // the summary's window: 7, 14 or 30
	View    string // one of the jobsView constants
	Job     string
	Queue   string
	Kind    string
	Outcome string
	Since   string // a runRanges key, or "" for any time
	Page    int    // of the per-class table or the attempts
	Q       string // the per-class table's search
	sortOrder
}

func parseJobRunForm(r *http.Request, days int) jobRunForm {
	q := r.URL.Query()
	f := jobRunForm{
		Days:    days,
		Job:     strings.TrimSpace(q.Get("job")),
		Queue:   strings.TrimSpace(q.Get("queue")),
		Kind:    q.Get("kind"),
		Outcome: q.Get("outcome"),
		Since:   q.Get("since"),
		Q:       searchText(q.Get("q")),

		sortOrder: parseSortOrder(q, jobColumns, store.SortFailing),
	}
	if len(f.Job) > 255 {
		f.Job = f.Job[:255]
	}
	if len(f.Queue) > 255 {
		f.Queue = f.Queue[:255]
	}
	if !slices.Contains(store.JobKinds, f.Kind) {
		f.Kind = ""
	}
	if !slices.Contains(store.JobOutcomes, f.Outcome) {
		f.Outcome = ""
	}
	if _, ok := runRanges[f.Since]; !ok {
		f.Since = ""
	}
	f.Page = parsePage(q)
	// Attempt filters only exist on the attempts tab, so a URL with one
	// (an older link, or ?outcome=failed typed by hand) opens it.
	switch view := q.Get("view"); view {
	case jobsViewClasses, jobsViewAttempts, jobsViewQueues, jobsViewWorkers:
		f.View = view
	default:
		f.View = jobsViewClasses
		if f.Filtered() {
			f.View = jobsViewAttempts
		}
	}
	return f
}

func (f jobRunForm) filter(sc store.TelemetryScope, now time.Time) store.JobRunFilter {
	sf := store.JobRunFilter{
		ProjectID: sc.ProjectID, Environment: sc.Environment,
		JobName: f.Job, Queue: f.Queue, Kind: f.Kind, Outcome: f.Outcome, Page: f.Page, PerPage: 25,
	}
	if d, ok := runRanges[f.Since]; ok {
		sf.Since = now.Add(-d)
	}
	return sf
}

// values encodes the form, leaving out defaults so URLs stay short.
func (f jobRunForm) values() url.Values {
	v := url.Values{}
	set := func(k, val string) {
		if val != "" {
			v.Set(k, val)
		}
	}
	if f.Days != 30 && f.Days != 0 {
		v.Set("range", strconv.Itoa(f.Days)+"d")
	}
	if f.View != jobsViewClasses && f.View != "" {
		v.Set("view", f.View)
	} else {
		set("q", f.Q)
		order := map[string]string{}
		f.addTo(order, jobColumns, store.SortFailing)
		for k, val := range order {
			v.Set(k, val)
		}
	}
	set("job", f.Job)
	set("queue", f.Queue)
	set("kind", f.Kind)
	set("outcome", f.Outcome)
	set("since", f.Since)
	if f.Page > 1 {
		v.Set("page", strconv.Itoa(f.Page))
	}
	return v
}

func (f jobRunForm) url() string {
	if enc := f.values().Encode(); enc != "" {
		return "/jobs?" + enc
	}
	return "/jobs"
}

// PageURL links to another page of the same jobs or runs.
func (f jobRunForm) PageURL(page int) string { f.Page = page; return f.url() }

// JobURL opens the attempts tab filtered to one job class and queue.
func (f jobRunForm) JobURL(job, queue string) string {
	f.View, f.Job, f.Queue, f.Page = jobsViewAttempts, job, queue, 1
	return f.url()
}

// RangeURL changes the summary's window, keeping the tab and filters.
func (f jobRunForm) RangeURL(days int) string { f.Days, f.Page = days, 1; return f.url() }

// Attempts reports whether the attempts tab is selected.
func (f jobRunForm) Attempts() bool { return f.View == jobsViewAttempts }

// TabURL switches tab, keeping the summary's window. The attempts tab keeps
// its filters; the others have none.
func (f jobRunForm) TabURL(view string) string {
	if view != jobsViewAttempts {
		return jobRunForm{Days: f.Days, View: view}.url()
	}
	f.View, f.Page = jobsViewAttempts, 1
	return f.url()
}

// Path is the page's address without its state.
func (f jobRunForm) Path() string { return "/jobs" }

// Columns lists the per-class table's columns.
func (f jobRunForm) Columns() []sortColumn { return jobColumns }

// SortURL orders the per-class table by a column, or reverses it if it
// already is, from the first page.
func (f jobRunForm) SortURL(c sortColumn) string {
	f.sortOrder, f.Page = f.by(c), 1
	return f.url()
}

// Hidden lists the state the search form must carry along.
func (f jobRunForm) Hidden() map[string]string {
	out := map[string]string{}
	if f.Days != 30 {
		out["range"] = strconv.Itoa(f.Days) + "d"
	}
	f.addTo(out, jobColumns, store.SortFailing)
	return out
}

// Filtered reports whether any recent-runs filter is applied.
func (f jobRunForm) Filtered() bool {
	return f.Job != "" || f.Queue != "" || f.Kind != "" || f.Outcome != "" || f.Since != ""
}

// ClearURL drops the attempts list's filters, keeping its tab and the summary's window.
func (f jobRunForm) ClearURL() string {
	return jobRunForm{Days: f.Days, View: jobsViewAttempts}.url()
}

// jobRunRow is one recent run with what it links to.
type jobRunRow struct {
	store.JobRun
	ProjectName string
	// DeliveryURL is the notification or mail page for a queued
	// notification or mailable.
	DeliveryURL string
}

// queueSizeRow is one queue and how many jobs wait in it.
type queueSizeRow struct {
	store.QueueSize
	ProjectName string
	Spark       string
	Workers     *store.WorkerQueue // nil when the app's workers don't report
}

// queueView is what the Jobs page tells about queues.
type queueView struct {
	Rows   []queueSizeRow
	Totals store.QueueSizeTotals
	Apps   bool // the rows are from several apps or environments
}

func (h *Handler) queueSizes(ctx context.Context, sc store.TelemetryScope, names map[int64]string, workers workerView, limit int) (queueView, error) {
	queues, totals, err := h.store.QueueSizes(ctx, sc, limit)
	if err != nil {
		return queueView{}, err
	}
	rows := make([]queueSizeRow, len(queues))
	apps := false
	for i, q := range queues {
		apps = apps || q.ProjectID != queues[0].ProjectID || q.Environment != queues[0].Environment
		rows[i] = queueSizeRow{QueueSize: q, ProjectName: names[q.ProjectID], Workers: workers.queueWorkers(q)}
		if len(q.Trend) > 1 {
			rows[i].Spark = sparkline(q.Trend)
		}
	}
	return queueView{rows, totals, apps}, nil
}

func (h *Handler) jobsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, names, days, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseJobRunForm(r, days)
	policy, err := h.retention(ctx)
	if err != nil {
		h.serverError(w, err)
		return
	}
	// Only the selected tab's table is queried.
	var page store.JobRunPage
	if form.Attempts() {
		if page, err = h.store.ListJobRuns(ctx, form.filter(sc, time.Now())); err != nil {
			h.serverError(w, err)
			return
		}
	}
	rows := make([]jobRunRow, len(page.Runs))
	for i, run := range page.Runs {
		rows[i] = jobRunRow{JobRun: run, ProjectName: names[run.ProjectID]}
		switch run.Kind {
		case "notification":
			rows[i].DeliveryURL = notificationsPage.Path
		case "mail":
			rows[i].DeliveryURL = mailPage.Path
		}
	}
	data := map[string]any{
		"Form":        form,
		"Range":       days,
		"Runs":        rows,
		"Page":        page,
		"First":       (page.Page-1)*page.PerPage + 1,
		"Last":        (page.Page-1)*page.PerPage + len(page.Runs),
		"ShortHours":  policy.ShortHours,
		"Kinds":       store.JobKinds,
		"Outcomes":    store.JobOutcomes,
		"ScopeName":   names[sc.ProjectID],
		"Env":         sc.Environment,
		"FailedURL":   queueForm{}.url(),
		"WorkerLimit": int64(workerLimit),
	}
	// Filter changes swap only the results; the browser URL follows (hx-push-url).
	if isHTMX(r) && r.Header.Get("HX-Target") == "run-results" {
		h.render(w, http.StatusOK, "jobs", "run_results", h.newPage(r, "Jobs", "jobs", data))
		return
	}

	if err := h.jobsTab(ctx, form, sc, names, days, data); err != nil {
		h.serverError(w, err)
		return
	}
	// Switching tabs leaves the charts alone, so they aren't queried again.
	if isHTMX(r) && r.Header.Get("HX-Target") == "job-tables" {
		data["Tabs"] = true
		h.render(w, http.StatusOK, "jobs", "job_view", h.newPage(r, "Jobs", "jobs", data))
		return
	}
	summary, trend, err := h.store.JobRunOverview(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	if summary.Runs > 0 {
		data["Tabs"] = true
	}
	title := fmt.Sprintf(" per day, last %d days", days)
	data["Summary"] = summary
	data["RunsChart"] = newJobRunsChart("Job runs"+title, trend)
	data["DurationChart"], data["WaitChart"] = newJobTimeCharts("Job duration"+title, "Queue wait"+title, trend)
	h.render(w, http.StatusOK, "jobs", "", h.newPage(r, "Jobs", "jobs", data))
}

// jobsTab adds what the selected tab shows.
func (h *Handler) jobsTab(ctx context.Context, form jobRunForm, sc store.TelemetryScope, names map[int64]string, days int, data map[string]any) error {
	// Every tab tells how many queues and workers there are, and which queues
	// need attention. Only their own tab lists more than the first.
	queueRows, workerRows := 1, 1
	switch form.View {
	case jobsViewQueues:
		queueRows = queueLimit
	case jobsViewWorkers:
		workerRows = workerLimit
	}
	workers, err := h.workers(ctx, sc, names, workerRows)
	if err != nil {
		return err
	}
	queues, err := h.queueSizes(ctx, sc, names, workers, queueRows)
	if err != nil {
		return err
	}
	data["Workers"], data["Queues"] = workers, queues
	data["Tabs"] = form.View != jobsViewClasses || workers.Known || queues.Totals.Queues > 0

	switch form.View {
	case jobsViewAttempts:
		data["Facets"], err = h.store.JobRunFacets(ctx, sc, days)
		return err
	case jobsViewClasses:
	default:
		return nil
	}
	stats, pager, err := loadPage(&form.Page, store.StatsQuery{Search: form.Q, Sort: form.Sort, Asc: form.Asc, Limit: statsLimit},
		func(q store.StatsQuery) ([]store.JobRunStat, int, error) {
			return h.store.JobRunStats(ctx, sc, days, q)
		})
	if err != nil {
		return err
	}
	failed, err := h.store.QueueSummary(ctx, sc.ProjectID, queueDays)
	if err != nil {
		return err
	}
	data["Failed"] = failed
	data["Form"], data["Stats"], data["Total"], data["Pager"] = form, stats, pager.Total, pager
	data["OtherName"] = store.JobOtherName
	return nil
}

// Three charts share the row, so they are narrower than a pair's.
const jobChartW = 380.0

// newJobRunsChart stacks each day's runs by how they ended.
func newJobRunsChart(label string, trend []store.JobRunDay) BarChart {
	steps := make([]chartStep, len(trend))
	for i, d := range trend {
		steps[i] = chartStep{d.Day, []int64{d.Succeeded, d.Released, d.Failed + d.TimedOut}}
	}
	c := newStackedChart(label, steps, []Series{
		{Name: "Succeeded", Class: "status-success"}, {Name: "Retried", Class: "status-client"}, {Name: "Failed", Class: "status-failure"},
	}, jobChartW, requestChartH, dayScale)
	c.HideLegend = true // the card's heading is one
	return c
}

// newJobTimeCharts draws how long each day's runs took and how long they
// waited in the queue before that.
func newJobTimeCharts(durationLabel, waitLabel string, trend []store.JobRunDay) (duration, wait BarChart) {
	runs, waits := make([]durationPoint, len(trend)), make([]durationPoint, len(trend))
	for i, d := range trend {
		runs[i] = durationPoint{At: d.Day, Avg: d.AvgMs(), P95: d.P95Ms(), Any: d.Runs > 0}
		waits[i] = durationPoint{At: d.Day, Avg: d.AvgWaitMs(), P95: d.P95WaitMs(), Any: d.Waited > 0}
	}
	return newDurationChart(durationLabel, runs, jobChartW, dayScale, durationText, "ms", "No runs"),
		newDurationChart(waitLabel, waits, jobChartW, dayScale, durationText, "ms", "No waits reported")
}

// outcomeLabel names the outcome of a job run, a scheduled task or an
// outgoing call.
func outcomeLabel(outcome string) string {
	switch outcome {
	case store.JobSucceeded:
		return "Succeeded"
	case store.JobReleased:
		return "Retried"
	case store.JobFailed:
		return "Failed"
	case store.JobTimedOut: // and store.OutgoingTimedOut
		return "Timed out"
	case store.ScheduleSkipped:
		return "Skipped"
	case store.OutgoingOK:
		return "OK"
	case store.OutgoingClientError:
		return "Client error"
	case store.OutgoingRateLimited:
		return "Rate limited"
	case store.OutgoingServerError:
		return "Server error"
	case store.OutgoingConnectionFailed:
		return "No connection"
	}
	return outcome
}
