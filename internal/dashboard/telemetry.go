package dashboard

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	Name      string // what is sent: Notification or Mailable
	Channel   string // and by what: Channel or Mailer
	Extra     string // recent failures: "to" (notifiable) or "recipients"
	EmptyText string
	columns   []sortColumn
}

// deliveryColumns are the table's columns. The most failures come first until
// another one is chosen.
func deliveryColumns(name, channel string) []sortColumn {
	return []sortColumn{
		{Sort: store.SortName, Label: name, Text: true},
		{Sort: store.SortChannel, Label: channel, Class: "hide-sm", Text: true},
		{Sort: store.SortBusiest, Label: "Sent", Class: "num"},
		{Sort: store.SortFailing, Label: "Failed", Class: "num"},
		{Sort: store.SortRate, Label: "Failure rate", Class: "num hide-sm"},
		{Sort: store.SortLastRun, Label: "Latest", Class: "wide-col", Title: "Sent or failed"},
	}
}

var (
	notificationsPage = deliveryPage{
		Kind: store.NotificationDeliveries, Nav: "app_notifications", Path: "/app-notifications",
		Title: "App notifications", Lead: "Laravel notifications your app sent", Icon: "send",
		Name: "Notification", Channel: "Channel", Extra: "to", columns: deliveryColumns("Notification", "Channel"),
		EmptyText: "Update the Laravel package and notifications are reported automatically, with no changes to your code. Each channel (mail, database, Slack, SMS) is counted separately, and failures come with the reason.",
	}
	mailPage = deliveryPage{
		Kind: store.MailDeliveries, Nav: "mail", Path: "/mail",
		Title: "Mail", Lead: "Email your app sent directly", Note: "Email sent by notifications is under Notifications.", Icon: "mail",
		Name: "Mailable", Channel: "Mailer", Extra: "recipients", columns: deliveryColumns("Mailable", "Mailer"),
		EmptyText: "Mail sent with Mail::to()->send(), Mailables and Mail::raw is reported automatically. Only the number of recipients is stored, never their addresses.",
	}
)

const (
	statsLimit = 50 // rows on a page of a per-name table
	listLimit  = 20 // failure reasons, or recent failures and runs

	channelLimit = 7 // channels or mailers listed beside the charts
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
	form := parseTableForm(r, p.Path, days, p.columns, runsFailed)
	data := map[string]any{
		"Page":      p,
		"Form":      form,
		"Summary":   summary,
		"ListLimit": listLimit,
		"Names":     names,
		"ScopeName": names[sc.ProjectID],
		"Env":       sc.Environment,
	}
	if summary.Attempts() > 0 {
		if err := h.deliveryLists(r, sc, p, form, data); err != nil {
			h.serverError(w, err)
			return
		}
	}
	h.render(w, http.StatusOK, "deliveries", "", h.newPage(r, p.Title, p.Nav, data))
}

// deliveryLists loads the charts, the table and the failures of a page that
// has any deliveries.
func (h *Handler) deliveryLists(r *http.Request, sc store.TelemetryScope, p deliveryPage, form tableForm, data map[string]any) error {
	ctx := r.Context()
	trend, err := h.store.DeliveryTrend(ctx, p.Kind, sc, form.Days)
	if err != nil {
		return err
	}
	title := fmt.Sprintf(" per day, last %d days", form.Days)
	data["SentChart"] = newDeliveryChart(p.Title+title, trend)
	data["RateChart"] = newFailureRateChart(p.Title+", failure rate"+title, trend, dayScale, "Attempts", "Nothing sent")
	if data["Channels"], data["ChannelTotal"], err = h.store.DeliveryChannels(ctx, p.Kind, sc, form.Days, channelLimit); err != nil {
		return err
	}
	stats, pager, err := loadPage(&form.Page, form.query(statsLimit), func(q store.StatsQuery) ([]store.DeliveryStat, int, error) {
		return h.store.DeliveryStats(ctx, p.Kind, sc, form.Days, q)
	})
	if err != nil {
		return err
	}
	data["Form"], data["Stats"], data["Total"], data["Pager"] = form, stats, pager.Total, pager
	if form.Runs == runsFailed {
		data["Failures"], err = h.store.DeliveryFailures(ctx, p.Kind, sc, listLimit)
	} else {
		data["Reasons"], err = h.store.DeliveryFailureGroups(ctx, p.Kind, sc, form.Days, listLimit)
	}
	return err
}

func newDeliveryChart(label string, trend []store.DayCount) BarChart {
	steps := make([]chartStep, len(trend))
	for i, d := range trend {
		steps[i] = chartStep{d.Day, []int64{d.Errors, d.QueueFailures}}
	}
	c := newStackedChart(label, steps, []Series{{Name: "Sent", Class: "status-success"}, {Name: "Failed", Class: "status-failure"}}, jobChartW, requestChartH, dayScale)
	c.HideLegend = true // the card's heading is one
	return c
}

// newFailureRateChart draws the share of each step's attempts that failed
// (QueueFailures; Errors succeeded). all names the attempts in the table
// view, and none is the tooltip of a step without any.
func newFailureRateChart(label string, trend []store.DayCount, scale chartScale, all, none string) BarChart {
	points := make([]sharePoint, len(trend))
	for i, d := range trend {
		points[i] = sharePoint{d.Day, d.QueueFailures, d.Errors + d.QueueFailures}
	}
	return newShareChart(label, points, scale, Series{Name: "Failed", Class: "series-2"}, all, none)
}

// sharePoint is one step of a share chart: Part of All.
type sharePoint struct {
	At        time.Time
	Part, All int64
}

// newShareChart draws a part as a percentage of all, on a scale of its own:
// stacked on thousands of others, a handful is too thin to see. Steps
// without any leave a gap.
func newShareChart(label string, trend []sharePoint, scale chartScale, part Series, all, none string) BarChart {
	points := make([]durationPoint, len(trend))
	for i, p := range trend {
		points[i].At = p.At
		if p.All > 0 {
			points[i].P95, points[i].Any = (p.Part*1000+p.All/2)/p.All, true // in tenths of a percent
		}
	}
	text := func(tenths int64) string { return strconv.FormatFloat(float64(tenths)/10, 'f', -1, 64) + "%" }
	c := newDurationChart(label, points, jobChartW, scale, text, "", none)
	c.Lines, c.Empty = c.Lines[1:], false // none of them is a line along the bottom
	c.Lines[0].Class = part.Class
	c.Series = []Series{part, {Name: all}}
	for i, p := range trend {
		c.Rows[i].Values = []int64{p.Part, p.All}
		if p.All > 0 {
			c.Bars[i].Tip = fmt.Sprintf("%s · %s %s: %d of %d", p.At.Format(scale.tip), text(points[i].P95), strings.ToLower(part.Name), p.Part, p.All)
		}
	}
	return c
}
