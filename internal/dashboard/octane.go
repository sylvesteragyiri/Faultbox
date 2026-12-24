package dashboard

import (
	"net/http"
	"net/url"
	"slices"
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

// octaneForm is the page's state, from the query string.
type octaneForm struct {
	Range outgoingRange
	Kind  string
}

func parseOctaneForm(r *http.Request) octaneForm {
	q := r.URL.Query()
	f := octaneForm{Range: octaneRanges[0], Kind: q.Get("kind")}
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
	v := url.Values{}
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

// KindURL changes the request filter.
func (f octaneForm) KindURL(kind string) string { f.Kind = kind; return f.url() }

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
		"Seen":        totals.Reports > 0 || !now.ReportedAt.IsZero(),
		"WorkerLimit": octaneWorkerLimit, "RequestLimit": octaneRequestLimit, "ManyProjects": sc.ProjectID == 0,
	}
	if data["Seen"] == true {
		workers, err := h.store.OctaneWorkers(ctx, sc, octaneWorkerLimit)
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
		data["Workers"], data["Requests"], data["Streams"] = rows, list, streams
		data["Charts"] = newScaledPairCharts("Octane workers per "+form.Range.Per+", last "+form.Range.Text, trend,
			"Busy workers", "Minutes with every worker busy", form.Range.scale)
	}
	h.render(w, http.StatusOK, "octane", "", h.newPage(r, "Octane", "octane", data))
}
