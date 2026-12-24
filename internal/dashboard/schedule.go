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

// The Scheduled tasks page (M9), built like the Jobs page: a summary and a
// table per task from the daily rollup, and a list of single runs, where
// successful ones and skips are kept only for the short-lived retention
// period.

// The page's two tabs.
const (
	scheduleViewTasks = "tasks"
	scheduleViewRuns  = "runs"
)

var scheduleSorts = []choice{
	{string(store.SortFailing), "Needs attention"}, {string(store.SortNext), "Due next"},
	{string(store.SortBusiest), "Busiest"}, {string(store.SortSlowest), "Slowest"},
}

// scheduleForm is the page's state, from the query string.
type scheduleForm struct {
	Days   int
	View   string
	Task   int64 // 0 for any
	Status string
	Since  string // a runRanges key, or "" for any time
	Page   int
	Q      string
	Sort   string
}

func parseScheduleForm(r *http.Request, days int) scheduleForm {
	q := r.URL.Query()
	f := scheduleForm{Days: days, View: scheduleViewTasks, Status: q.Get("status"), Since: q.Get("since"),
		Q: searchText(q.Get("q")), Sort: sortValue(q.Get("sort"), scheduleSorts)}
	f.Task, _ = strconv.ParseInt(q.Get("task"), 10, 64)
	f.Task = max(0, f.Task)
	if !slices.Contains(store.ScheduleStatuses, f.Status) {
		f.Status = ""
	}
	if _, ok := runRanges[f.Since]; !ok {
		f.Since = ""
	}
	f.Page, _ = strconv.Atoi(q.Get("page"))
	f.Page = max(1, f.Page)
	// Run filters only exist on the runs tab, so a URL with one opens it.
	if view := q.Get("view"); view == scheduleViewRuns || (view != scheduleViewTasks && (f.Filtered() || f.Page > 1)) {
		f.View = scheduleViewRuns
	}
	return f
}

func (f scheduleForm) filter(sc store.TelemetryScope, now time.Time) store.ScheduleRunFilter {
	sf := store.ScheduleRunFilter{ProjectID: sc.ProjectID, Environment: sc.Environment, TaskID: f.Task, Status: f.Status, Page: f.Page, PerPage: 25}
	if d, ok := runRanges[f.Since]; ok {
		sf.Since = now.Add(-d)
	}
	return sf
}

// url encodes the form, leaving out defaults so URLs stay short.
func (f scheduleForm) url() string {
	v := url.Values{}
	set := func(k, val string) {
		if val != "" {
			v.Set(k, val)
		}
	}
	if f.Days != 30 {
		v.Set("range", strconv.Itoa(f.Days)+"d")
	}
	if f.Runs() {
		v.Set("view", scheduleViewRuns)
		if f.Task > 0 {
			v.Set("task", strconv.FormatInt(f.Task, 10))
		}
		set("status", f.Status)
		set("since", f.Since)
		if f.Page > 1 {
			v.Set("page", strconv.Itoa(f.Page))
		}
	} else {
		set("q", f.Q)
		if f.Sort != scheduleSorts[0].Value {
			set("sort", f.Sort)
		}
	}
	if enc := v.Encode(); enc != "" {
		return "/schedule?" + enc
	}
	return "/schedule"
}

// Runs reports whether the runs tab is selected.
func (f scheduleForm) Runs() bool { return f.View == scheduleViewRuns }

// Filtered reports whether any filter of the runs list is applied.
func (f scheduleForm) Filtered() bool { return f.Task > 0 || f.Status != "" || f.Since != "" }

// PageURL links to another page of the same runs.
func (f scheduleForm) PageURL(page int) string { f.Page = page; return f.url() }

// RangeURL changes the summary's window, keeping the tab and filters.
func (f scheduleForm) RangeURL(days int) string { f.Days, f.Page = days, 1; return f.url() }

// TaskURL opens the runs tab filtered to one task.
func (f scheduleForm) TaskURL(id int64) string {
	return scheduleForm{Days: f.Days, View: scheduleViewRuns, Task: id}.url() + "#schedule-tables"
}

// TabURL switches tab, keeping the summary's window.
func (f scheduleForm) TabURL(view string) string {
	return scheduleForm{Days: f.Days, View: view, Sort: scheduleSorts[0].Value}.url() + "#schedule-tables"
}

// ClearURL drops the runs list's filters.
func (f scheduleForm) ClearURL() string { return f.TabURL(scheduleViewRuns) }

// Path, Sorts and Hidden serve the search form shared with the other
// telemetry pages (stats_tools).
func (f scheduleForm) Path() string { return "/schedule" }

// Sorts lists the task table's orders.
func (f scheduleForm) Sorts() []choice { return scheduleSorts }

// Hidden lists the state the search form must carry along.
func (f scheduleForm) Hidden() map[string]string {
	if f.Days != 30 {
		return map[string]string{"range": strconv.Itoa(f.Days) + "d"}
	}
	return nil
}

// scheduleTaskURL is where to see what a task did: its command's runs, or
// the attempts of the job it dispatches.
func scheduleTaskURL(kind, name string) string {
	switch kind {
	case "command":
		return "/commands?" + url.Values{"q": {name}}.Encode()
	case "job":
		return jobRunForm{Days: 30}.JobURL(name, "")
	}
	return ""
}

// timeUntil is timeAgo for what's still to come.
func timeUntil(t time.Time) string {
	d := time.Until(t)
	switch {
	case d < time.Minute:
		return "in under a minute"
	case d < time.Hour:
		return "in " + plural(int(d/time.Minute), "minute")
	case d < 48*time.Hour:
		return "in " + plural(int(d/time.Hour), "hour")
	}
	return "in " + plural(int(d/(24*time.Hour)), "day")
}

func (h *Handler) schedulePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, names, days, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseScheduleForm(r, days)
	policy, err := h.retention(ctx)
	if err != nil {
		h.serverError(w, err)
		return
	}
	// Only the selected tab's table is queried.
	var page store.ScheduleRunPage
	if form.Runs() {
		if page, err = h.store.ListScheduleRuns(ctx, form.filter(sc, time.Now())); err != nil {
			h.serverError(w, err)
			return
		}
	}
	data := map[string]any{
		"Form":       form,
		"Range":      days,
		"Page":       page,
		"First":      (page.Page-1)*page.PerPage + 1,
		"Last":       (page.Page-1)*page.PerPage + len(page.Runs),
		"ShortHours": policy.ShortHours,
		"Statuses":   store.ScheduleStatuses,
		"Names":      names,
		"ScopeName":  names[sc.ProjectID],
		"Env":        sc.Environment,
	}
	// Filter changes swap only the results; the browser URL follows (hx-push-url).
	if isHTMX(r) && r.Header.Get("HX-Target") == "run-results" {
		h.render(w, http.StatusOK, "schedule", "schedule_results", h.newPage(r, "Scheduled tasks", "schedule", data))
		return
	}

	summary, err := h.store.ScheduleSummary(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	trend, err := h.store.ScheduleTrend(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	tasks, late, err := h.store.ScheduleHealth(ctx, sc)
	if err != nil {
		h.serverError(w, err)
		return
	}
	if form.Runs() {
		data["Choices"], err = h.store.ScheduleChoices(ctx, sc, form.Task)
	} else {
		data["Tasks"], err = h.store.ScheduledTasks(ctx, sc, days, store.StatsQuery{Search: form.Q, Sort: store.StatsSort(form.Sort), Limit: statsLimit})
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	data["Summary"] = summary
	data["Charts"] = newPairCharts(fmt.Sprintf("Scheduled runs per day, last %d days", days), trend, "Succeeded", "Failed")
	data["TaskCount"], data["Late"] = tasks, late
	data["Limit"] = statsLimit
	data["OtherName"] = store.ScheduleOtherName
	h.render(w, http.StatusOK, "schedule", "", h.newPage(r, "Scheduled tasks", "schedule", data))
}
