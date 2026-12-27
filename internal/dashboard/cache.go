package dashboard

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const cacheLimit = 100 // key patterns on a page

// cacheColumns are the key patterns table's columns. The most failed writes
// come first until another one is chosen, and then the busiest patterns.
var cacheColumns = []sortColumn{
	{Sort: store.SortKey, Label: "Key pattern", Text: true},
	{Sort: store.SortHitRate, Label: "Hit rate", Class: "num", Title: "Reads found in the cache", Text: true}, // the lowest are the ones to look at
	{Sort: store.SortHits, Label: "Hits", Class: "num hide-sm"},
	{Sort: store.SortMisses, Label: "Misses", Class: "num"},
	{Sort: store.SortWrites, Label: "Writes", Class: "num wide-col"},
	{Sort: store.SortDeletes, Label: "Deletes", Class: "num wide-col"},
	{Sort: store.SortFailing, Label: "Failed", Class: "num", Title: "Writes and deletes the store refused"},
	{Sort: store.SortLastRun, Label: "Last used", Class: "hide-sm"},
}

func (h *Handler) cache(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, names, days, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	summary, trend, err := h.store.CacheOverview(ctx, sc, days)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseTableForm(r, "/cache", days, cacheColumns)
	data := map[string]any{
		"Form":      form,
		"Summary":   summary,
		"OtherKey":  store.CacheOtherKey,
		"ScopeName": names[sc.ProjectID],
		"Env":       sc.Environment,
	}
	if summary.Operations() > 0 {
		title := fmt.Sprintf(" per day, last %d days", days)
		data["ReadsChart"], data["RateChart"], data["WritesChart"] = newCacheCharts(title, trend)
		stores, err := h.store.CacheStores(ctx, sc, days)
		if err != nil {
			h.serverError(w, err)
			return
		}
		name := r.URL.Query().Get("store")
		if slices.ContainsFunc(stores, func(s store.CacheStoreStat) bool { return s.Store == name }) {
			form.Store = name
		}
		stats, pager, err := loadPage(&form.Page, form.query(cacheLimit), func(q store.StatsQuery) ([]store.CacheStat, int, error) {
			return h.store.CacheStats(ctx, sc, days, form.Store, q)
		})
		if err != nil {
			h.serverError(w, err)
			return
		}
		data["Form"], data["Stores"] = form, stores
		data["Stats"], data["Total"], data["Pager"] = stats, pager.Total, pager
	}
	h.render(w, http.StatusOK, "cache", "", h.newPage(r, "Cache", "cache", data))
}

// newCacheCharts draws what reads found, the share of them that hit, and
// what was written.
func newCacheCharts(title string, trend []store.CacheDay) (reads, rate, writes BarChart) {
	read, share, write := make([]chartStep, len(trend)), make([]sharePoint, len(trend)), make([]chartStep, len(trend))
	for i, d := range trend {
		read[i] = chartStep{d.Day, []int64{d.Hits, d.Misses}}
		share[i] = sharePoint{d.Day, d.Hits, d.Reads()}
		write[i] = chartStep{d.Day, []int64{d.Writes, d.Deletes, d.Failures}}
	}
	reads = newStackedChart("Cache reads"+title, read,
		[]Series{{Name: "Hits", Class: "status-success"}, {Name: "Misses", Class: "status-client"}}, jobChartW, requestChartH, dayScale)
	writes = newStackedChart("Cache writes"+title, write,
		[]Series{{Name: "Written", Class: "status-success"}, {Name: "Deleted", Class: "status-client"}, {Name: "Failed", Class: "status-failure"}}, jobChartW, requestChartH, dayScale)
	reads.HideLegend, writes.HideLegend = true, true // the cards' headings are one
	return reads, newShareChart("Cache hit rate"+title, share, dayScale, Series{Name: "Hits", Class: "series-1"}, "Reads", "No reads"), writes
}
