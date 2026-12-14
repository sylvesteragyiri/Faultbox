package dashboard

import (
	"fmt"
	"net/http"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Telemetry pages: Laravel notifications, mail and artisan commands the
// monitored apps send and run, scoped by the project and environment
// switcher.

// telemetryScope reads the switcher and the range tabs (7, 14 or 30 days).
func (h *Handler) telemetryScope(r *http.Request) (store.TelemetryScope, map[int64]string, int, error) {
	days := 30
	switch r.URL.Query().Get("range") {
	case "7d":
		days = 7
	case "14d":
		days = 14
	}
	names, _, err := h.projectNames(r)
	if err != nil {
		return store.TelemetryScope{}, nil, days, err
	}
	scope := scopeFrom(r)
	if _, ok := names[scope.ProjectID]; !ok {
		scope.ProjectID = 0
	}
	return store.TelemetryScope{ProjectID: scope.ProjectID, Environment: scope.Env}, names, days, nil
}

// deliveryPage describes one of the two delivery pages.
type deliveryPage struct {
	Kind      store.DeliveryKind
	Nav       string
	Path      string
	Title     string
	Lead      string // the subtitle, up to the scope
	Note      string // a sentence after it, if any
	Icon      string
	NameLabel string // column header: Notification / Mailable
	ChanLabel string // column header: Channel / Mailer
	NameNoun  string // stat label: Notification classes / Mailables
	Extra     string // recent failures: "to" (notifiable) or "recipients"
	EmptyText string
}

var (
	notificationsPage = deliveryPage{
		Kind: store.NotificationDeliveries, Nav: "app_notifications", Path: "/app-notifications",
		Title: "App notifications", Lead: "Laravel notifications your app sent", Icon: "send",
		NameLabel: "Notification", ChanLabel: "Channel", NameNoun: "Notification classes", Extra: "to",
		EmptyText: "Update the Laravel package and notifications are reported automatically, with no changes to your code. Each channel (mail, database, Slack, SMS) is counted separately, and failures come with the reason.",
	}
	mailPage = deliveryPage{
		Kind: store.MailDeliveries, Nav: "mail", Path: "/mail",
		Title: "Mail", Lead: "Email your app sent directly", Note: "Email sent by notifications is under Notifications.", Icon: "mail",
		NameLabel: "Mailable", ChanLabel: "Mailer", NameNoun: "Mailables", Extra: "recipients",
		EmptyText: "Mail sent with Mail::to()->send(), Mailables and Mail::raw is reported automatically. Only the number of recipients is stored, never their addresses.",
	}
)

// The orders each page's table offers; the first is the default.
var (
	deliverySorts = []choice{{string(store.SortFailing), "Failing"}, {string(store.SortRate), "Failure rate"}, {string(store.SortBusiest), "Busiest"}}
	runSorts      = []choice{{string(store.SortFailing), "Failing"}, {string(store.SortBusiest), "Busiest"}, {string(store.SortSlowest), "Slowest"}}
	cacheSorts    = []choice{{string(store.CacheByOperations), "Busiest"}, {string(store.CacheByMisses), "Most misses"}, {string(store.CacheByFailures), "Failed writes"}}
)

const (
	statsLimit = 50 // rows of a per-name table
	cacheLimit = 100
	listLimit  = 20 // failure reasons, or recent failures and runs
)

// The lists below a table, besides the default one of failure reasons.
const (
	runsFailed = "failed"
	runsAll    = "all"
)

func (h *Handler) appNotifications(w http.ResponseWriter, r *http.Request) {
	h.deliveries(w, r, notificationsPage)
}

func (h *Handler) mail(w http.ResponseWriter, r *http.Request) { h.deliveries(w, r, mailPage) }

func (h *Handler) deliveries(w http.ResponseWriter, r *http.Request, p deliveryPage) {
	ctx := r.Context()
	sc, names, days, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	summary, err := h.store.DeliverySummary(ctx, p.Kind, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	trend, err := h.store.DeliveryTrend(ctx, p.Kind, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseStatsForm(r, p.Path, days, deliverySorts, runsFailed)
	stats, err := h.store.DeliveryStats(ctx, p.Kind, sc, days, form.query(statsLimit))
	if err != nil {
		h.serverError(w, err)
		return
	}
	var (
		reasons  []store.DeliveryFailureGroup
		failures []store.DeliveryFailure
	)
	if form.Runs == runsFailed {
		failures, err = h.store.DeliveryFailures(ctx, p.Kind, sc, listLimit)
	} else {
		reasons, err = h.store.DeliveryFailureGroups(ctx, p.Kind, sc, days, listLimit)
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "deliveries", "", h.newPage(r, p.Title, p.Nav, map[string]any{
		"Page":      p,
		"Form":      form,
		"Range":     days,
		"Summary":   summary,
		"Charts":    newPairCharts(fmt.Sprintf("%s per day, last %d days", p.Title, days), trend, "Sent", "Failed"),
		"Stats":     stats,
		"Limit":     statsLimit,
		"ListLimit": listLimit,
		"Reasons":   reasons,
		"Failures":  failures,
		"Names":     names,
		"ScopeName": names[sc.ProjectID],
		"Env":       sc.Environment,
	}))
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
	trend, err := h.store.CommandTrend(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseStatsForm(r, "/commands", days, runSorts, runsFailed, runsAll)
	stats, err := h.store.CommandStats(ctx, sc, days, form.query(statsLimit))
	if err != nil {
		h.serverError(w, err)
		return
	}
	var (
		reasons []store.CommandFailureGroup
		runs    []store.CommandRun
	)
	if form.Runs == "" {
		reasons, err = h.store.CommandFailureGroups(ctx, sc, days, listLimit)
	} else {
		runs, err = h.store.RecentCommandRuns(ctx, sc, form.Runs == runsFailed, listLimit)
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "commands", "", h.newPage(r, "Commands", "commands", map[string]any{
		"Form":      form,
		"Range":     days,
		"Summary":   summary,
		"Charts":    newPairCharts(fmt.Sprintf("Command runs per day, last %d days", days), trend, "Succeeded", "Failed"),
		"Stats":     stats,
		"Limit":     statsLimit,
		"ListLimit": listLimit,
		"Reasons":   reasons,
		"Runs":      runs,
		"Names":     names,
		"ScopeName": names[sc.ProjectID],
		"Env":       sc.Environment,
	}))
}

func (h *Handler) cache(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, names, days, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseStatsForm(r, "/cache", days, cacheSorts)
	summary, err := h.store.CacheSummary(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	trend, err := h.store.CacheTrend(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	stores, err := h.store.CacheStores(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	stats, err := h.store.CacheStats(ctx, sc, days, store.CacheSort(form.Sort), form.Q, cacheLimit)
	if err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "cache", "", h.newPage(r, "Cache", "cache", map[string]any{
		"Form":      form,
		"Range":     days,
		"Summary":   summary,
		"Reads":     newSizedBarChart(fmt.Sprintf("Cache reads per day, last %d days", days), trend, []string{"Hits", "Misses"}, pairChartW, pairChartH),
		"HitRate":   newHitRateChart(fmt.Sprintf("Cache hit rate per day, last %d days", days), trend),
		"Limit":     cacheLimit,
		"Stores":    stores,
		"Stats":     stats,
		"OtherKey":  store.CacheOtherKey,
		"ScopeName": names[sc.ProjectID],
		"Env":       sc.Environment,
	}))
}
