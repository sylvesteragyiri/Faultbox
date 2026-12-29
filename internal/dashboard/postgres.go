package dashboard

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/pgmon"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	postgresPath        = "/postgres"
	postgresSampleLimit = 12      // 5-minute steps listed on a server's page: the last hour
	postgresMaxMinutes  = 24 * 60 // for an alert limit
	postgresMaxIgnore   = 300     // characters
)

// The columns of the servers table that no other table has.
const (
	sortPostgresConnections store.StatsSort = "connections"
	sortPostgresLimit       store.StatsSort = "limit"
	sortPostgresLongest     store.StatsSort = "longest"
	sortPostgresBlocked     store.StatsSort = "blocked"
	sortPostgresSize        store.StatsSort = "size"
)

var postgresColumns = []sortColumn{
	{Sort: store.SortName, Label: "Server", Text: true},
	{Sort: store.SortState, Label: "Status", Class: "hide-sm", Title: "Failing first, then the fullest"},
	{Sort: sortPostgresConnections, Label: "Connections", Class: "num"},
	{Sort: sortPostgresLimit, Label: "Of limit", Title: "The share of max_connections in use"},
	{Label: "Trend", Class: "wide-col", Title: "Its connections in this time range"},
	{Sort: sortPostgresLongest, Label: "Longest", Class: "num hide-sm", Title: "The longest query running at the last check"},
	{Sort: sortPostgresBlocked, Label: "Blocked", Class: "num hide-sm", Title: "Queries waiting for a lock at the last check"},
	{Sort: sortPostgresSize, Label: "Size", Class: "num hide-sm", Title: "All databases together"},
}

func postgresStateOf(t store.PostgresTarget) serverState {
	switch {
	case !t.Enabled:
		return serverState{Label: "Paused", Badge: "badge"}
	case t.LastError == pgmon.ServerFull.Error():
		return serverState{Label: "Full", Badge: "badge badge-off"}
	case t.LastError != "":
		return serverState{Label: "Failing", Badge: "badge badge-off"}
	case t.LastChecked.IsZero():
		return serverState{Label: "Waiting", Badge: "badge badge-info"}
	}
	return serverState{Label: "Healthy", Badge: "badge badge-ok"}
}

type postgresRow struct {
	store.PostgresStatus
	Badge serverState
	Spark string // connections in the time range
}

// urgency orders the server list: failing checks first, then the fullest
// servers, and paused ones last.
func (r postgresRow) urgency() int64 {
	switch {
	case !r.Target.Enabled:
		return -1
	case r.Target.LastError != "":
		return math.MaxInt64
	case r.State == nil || r.State.MaxConnections <= 0:
		return 0
	}
	return r.State.Connections * 1000 / r.State.MaxConnections
}

// postgresFigures are the columns that order by a figure of the last check.
var postgresFigures = map[store.StatsSort]func(store.PostgresState) int64{
	sortPostgresConnections: func(s store.PostgresState) int64 { return s.Connections },
	sortPostgresLimit:       func(s store.PostgresState) int64 { return s.Percent() },
	sortPostgresLongest:     func(s store.PostgresState) int64 { return s.LongestQueryMs },
	sortPostgresBlocked:     func(s store.PostgresState) int64 { return s.Blocked },
	sortPostgresSize:        func(s store.PostgresState) int64 { return s.SizeBytes },
}

// sortPostgresRows orders the servers. Ones without the figure come last
// either way, and equal ones keep the default order.
func sortPostgresRows(rows []postgresRow, o sortOrder) {
	figure := postgresFigures[o.Sort]
	slices.SortStableFunc(rows, func(a, b postgresRow) int {
		urgency := cmp.Compare(b.urgency(), a.urgency())
		by := 0
		switch {
		case o.Sort == store.SortName:
			by = cmp.Compare(strings.ToLower(a.Target.Name), strings.ToLower(b.Target.Name))
		case figure == nil:
			by = -urgency
		case a.State == nil || b.State == nil:
			if (a.State == nil) != (b.State == nil) {
				return cmp.Compare(btoi(a.State == nil), btoi(b.State == nil))
			}
		default:
			by = cmp.Compare(figure(*a.State), figure(*b.State))
		}
		if !o.Asc {
			by = -by
		}
		return cmp.Or(by, urgency)
	})
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// postgresSummary is the present state: the last successful check of every
// monitored server.
type postgresSummary struct {
	Total, Failing, Paused, Waiting int
	Connections, Blocked, SizeBytes int64
	Percent                         int64
	Fullest                         string // the server Percent is about
	Warned                          int    // servers past the first alert threshold
	Peak                            int64  // the most connections of all together in the time range
	PerMinute, PeakPerMinute        int64  // transactions in the latest step, and the busiest
}

func (sum *postgresSummary) add(r postgresRow) {
	sum.Total++
	switch r.Badge.Label {
	case "Failing", "Full":
		sum.Failing++
	case "Paused":
		sum.Paused++
	case "Waiting":
		sum.Waiting++
	}
	if r.State == nil || !r.Target.Enabled {
		return
	}
	sum.Connections += r.State.Connections
	sum.Blocked += r.State.Blocked
	sum.SizeBytes += r.State.SizeBytes
	pct := r.State.Percent()
	if sum.Fullest == "" || pct > sum.Percent {
		sum.Percent, sum.Fullest = pct, r.Target.Name
	}
	if pct >= pgmon.Thresholds[0] {
		sum.Warned++
	}
}

// postgresStep is one step of the time range for all monitored servers together.
type postgresStep struct {
	At             time.Time
	Checked, Known int // servers checked in this step, and in it or before
	Connections    int64
	Percent        int64
	Fullest        string
	Counted        bool // whether PerMinute is known
	PerMinute      int64
}

// postgresSteps adds up the servers. One that wasn't checked in a step counts
// with its last connections, or the total would dip whenever a check fails.
func postgresSteps(rows []postgresRow, trends map[int64][]store.PostgresPoint) []postgresStep {
	var out []postgresStep
	for _, r := range rows {
		points := trends[r.Target.ID]
		if points == nil || !r.Target.Enabled {
			continue
		}
		if out == nil {
			out = make([]postgresStep, len(points))
		}
		known, last := false, int64(0)
		for i, p := range points {
			s := &out[i]
			s.At = p.At
			if p.Checks > 0 {
				known, last = true, p.Connections
				s.Checked++
				if s.Fullest == "" || p.Percent > s.Percent {
					s.Percent, s.Fullest = p.Percent, r.Target.Name
				}
			}
			if p.CoveredMs > 0 {
				s.Counted = true
				s.PerMinute += p.PerMinute()
			}
			if known {
				s.Known++
				s.Connections += last
			}
		}
	}
	return out
}

// postgresSpark draws a server's connections, repeating the last figure where
// a check is missing. It is empty until there are two figures.
func postgresSpark(points []store.PostgresPoint) string {
	var values []int64
	for _, p := range points {
		switch {
		case p.Checks > 0:
			values = append(values, p.Connections)
		case len(values) > 0:
			values = append(values, values[len(values)-1])
		}
	}
	if len(values) < 2 {
		return ""
	}
	return sparkline(values)
}

func (h *Handler) postgresPage(w http.ResponseWriter, r *http.Request) {
	view := parseServerView(r, postgresPath, postgresPath, postgresColumns)
	view.sortOrder = parseSortOrder(r.URL.Query(), postgresColumns, store.SortState)
	statuses, err := h.store.PostgresStatuses(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	var trends map[int64][]store.PostgresPoint
	if len(statuses) > 0 {
		if trends, err = h.store.PostgresTrends(r.Context(), view.Range.Window); err != nil {
			h.serverError(w, err)
			return
		}
	}
	rows := make([]postgresRow, 0, len(statuses))
	var sum postgresSummary
	for _, s := range statuses {
		row := postgresRow{PostgresStatus: s, Badge: postgresStateOf(s.Target), Spark: postgresSpark(trends[s.Target.ID])}
		rows = append(rows, row)
		sum.add(row)
	}
	sortPostgresRows(rows, view.sortOrder)
	data := map[string]any{"Form": view, "Rows": rows, "WarnAt": pgmon.Thresholds[0]}
	if steps := postgresSteps(rows, trends); steps != nil {
		for _, s := range steps {
			sum.Peak = max(sum.Peak, s.Connections)
			if s.Counted {
				sum.PerMinute, sum.PeakPerMinute = s.PerMinute, max(sum.PeakPerMinute, s.PerMinute)
			}
		}
		data["Charts"] = true
		data["ConnectionsChart"], data["FullestChart"], data["TransactionsChart"] = newPostgresCharts(steps, view.Range)
	}
	data["Summary"] = sum
	pg := h.newPage(r, "PostgreSQL", "postgres", data)
	if r.URL.Query().Get("done") == "deleted" {
		pg.Flash = "PostgreSQL server and its history deleted."
	}
	h.render(w, http.StatusOK, "postgres", "", pg)
}

// newPostgresCharts draws the connections of all servers, the fullest one and
// the transactions.
func newPostgresCharts(steps []postgresStep, rg serverRange) (connections, fullest, transactions BarChart) {
	conns, full, rate := make([]linePoint, len(steps)), make([]linePoint, len(steps)), make([]linePoint, len(steps))
	for i, s := range steps {
		none := linePoint{At: s.At, Tip: "No checks"}
		conns[i], full[i], rate[i] = none, none, none
		if s.Checked == 0 {
			continue
		}
		note := ""
		if s.Checked < s.Known {
			note = fmt.Sprintf(" · %d of %d servers checked", s.Checked, s.Known)
		}
		conns[i] = linePoint{At: s.At, Value: s.Connections, Row: s.Connections, Tip: plural(int(s.Connections), "connection") + note, Any: true}
		full[i] = linePoint{At: s.At, Value: s.Percent, Row: s.Percent, Tip: fmt.Sprintf("%d%% · %s", s.Percent, s.Fullest), Any: true}
		rate[i].Tip = "Not counted yet"
		if s.Counted {
			rate[i] = linePoint{At: s.At, Value: s.PerMinute, Row: s.PerMinute, Tip: compact(s.PerMinute) + " a minute" + note, Any: true}
		}
	}
	title := " per " + rg.Per + ", last " + rg.Text
	connections, _ = newLineChart("Connections of all PostgreSQL servers, highest"+title, conns, Series{Name: "Connections", Class: "series-1"}, rg.scale, 0, niceScale, compact)
	fullest, _ = newLineChart("Connection limit in use on the fullest PostgreSQL server, highest"+title, full, Series{Name: "Of limit (%)", Class: "series-1"}, rg.scale, 0, percentScale, axisPercent)
	transactions, _ = newLineChart("Transactions a minute of all PostgreSQL servers, average"+title, rate, Series{Name: "Transactions a minute", Class: "series-1"}, rg.scale, 0, niceScale, compact)
	return connections, fullest, transactions
}

// postgresServerCharts are the charts of a server's page, with what stands
// above them.
type postgresServerCharts struct {
	Connections, Transactions, Longest, Hits, Temp, Size BarChart

	LimitDrawn               bool
	PerMinute, PeakPerMinute int64 // in the latest step, and the busiest
	PeakLongest, PeakBlocked int64
	Total                    store.PostgresCounts // of the time range
	Growth                   int64                // of the size over the time range
}

// RolledBack is the share of transactions that were rolled back, in percent
// with one decimal, or "" without any.
func (c postgresServerCharts) RolledBack() string {
	if c.Total.Transactions() == 0 {
		return ""
	}
	return tenths(c.Total.Rollbacks * 1000 / c.Total.Transactions())
}

// HitRate is the share of blocks found in PostgreSQL's memory, like RolledBack.
func (c postgresServerCharts) HitRate() string {
	if c.Total.HitPercent() < 0 {
		return ""
	}
	return tenths(c.Total.HitPercent())
}

func tenths(n int64) string {
	return strings.TrimSuffix(fmt.Sprintf("%d.%d", n/10, n%10), ".0") + "%"
}

func newPostgresServerCharts(points []store.PostgresPoint, limit int64, rg serverRange) postgresServerCharts {
	var out postgresServerCharts
	line := func() []linePoint { return make([]linePoint, len(points)) }
	conns, rate, longest, hits, temp, size := line(), line(), line(), line(), line(), line()
	firstSize, lastSize := int64(0), int64(0)
	for i, p := range points {
		none := linePoint{At: p.At, Tip: "No checks"}
		conns[i], rate[i], longest[i], hits[i], temp[i], size[i] = none, none, none, none, none, none
		if p.Checks == 0 {
			continue
		}
		out.PeakLongest, out.PeakBlocked = max(out.PeakLongest, p.LongestTxMs), max(out.PeakBlocked, p.Blocked)
		conns[i] = linePoint{At: p.At, Value: p.Connections, Row: p.Connections, Any: true,
			Tip: fmt.Sprintf("%d of %d · %d%% · %d active, %d idle in a transaction", p.Connections, p.MaxConnections, p.Percent, p.Active, p.IdleInTx)}
		longest[i] = linePoint{At: p.At, Value: p.LongestTxMs, Row: p.LongestTxMs, Any: true, Tip: durationText(p.LongestTxMs) + " · " + strconv.FormatInt(p.Blocked, 10) + " blocked"}
		if p.SizeBytes > 0 {
			size[i] = linePoint{At: p.At, Value: p.SizeBytes, Row: mebibytes(p.SizeBytes), Tip: humanBytes(p.SizeBytes), Any: true}
			if firstSize == 0 {
				firstSize = p.SizeBytes
			}
			lastSize = p.SizeBytes
		} else {
			size[i].Tip = "Not read yet"
		}
		if p.CoveredMs == 0 {
			rate[i].Tip, hits[i].Tip, temp[i].Tip = "Not counted yet", "Not counted yet", "Not counted yet"
			continue
		}
		n := p.PostgresCounts
		out.PerMinute, out.PeakPerMinute = n.PerMinute(), max(out.PeakPerMinute, n.PerMinute())
		out.Total.CoveredMs += n.CoveredMs
		out.Total.Commits += n.Commits
		out.Total.Rollbacks += n.Rollbacks
		out.Total.BlocksHit += n.BlocksHit
		out.Total.BlocksRead += n.BlocksRead
		out.Total.TempBytes += n.TempBytes
		out.Total.Deadlocks += n.Deadlocks
		rate[i] = linePoint{At: p.At, Value: n.PerMinute(), Row: n.PerMinute(), Any: true, Tip: compact(n.PerMinute()) + " a minute · " + compact(n.Rollbacks) + " rolled back"}
		temp[i] = linePoint{At: p.At, Value: n.TempBytes, Row: mebibytes(n.TempBytes), Any: true, Tip: humanBytes(n.TempBytes) + " · " + plural(int(n.Deadlocks), "deadlock")}
		hits[i].Tip = "Nothing read"
		if pct := n.HitPercent(); pct >= 0 {
			hits[i] = linePoint{At: p.At, Value: pct / 10, Row: pct / 10, Any: true, Tip: tenths(pct) + " from memory"}
		}
	}
	out.Growth = lastSize - firstSize
	title := " per " + rg.Per + ", last " + rg.Text
	one := func(name string) Series { return Series{Name: name, Class: "series-1"} }
	out.Connections, out.LimitDrawn = newLineChart("Connections, highest"+title, conns, one("Connections"), rg.scale, limit, niceScale, compact)
	out.Transactions, _ = newLineChart("Transactions a minute, average"+title, rate, one("Transactions a minute"), rg.scale, 0, niceScale, compact)
	out.Longest, _ = newLineChart("Longest open transaction"+title, longest, one("Longest (ms)"), rg.scale, 0, millisScale, durationText)
	out.Hits, _ = newLineChart("Cache hit rate"+title, hits, one("From memory (%)"), rg.scale, 0, percentScale, axisPercent)
	out.Temp, _ = newLineChart("Temporary files written"+title, temp, one("Written (MiB)"), rg.scale, 0, bytesScale, axisBytes)
	out.Size, _ = newLineChart("Size of all databases"+title, size, one("Size (MiB)"), rg.scale, 0, bytesScale, axisBytes)
	return out
}

// millisScale is niceScale for durations: its steps are round seconds, minutes
// or hours.
func millisScale(highest int64) (top, step int64) {
	step = 1000
	for _, s := range []int64{2, 5, 15, 30, 60, 120, 300, 900, 1800, 3600, 7200, 21_600, 43_200, 86_400} {
		if highest <= 4*step {
			break
		}
		step = s * 1000
	}
	for highest > 4*step {
		step *= 2
	}
	return max(1, (highest+step-1)/step) * step, step
}

// postgresForm holds the values a form re-renders with after a failed save.
// The URL is deliberately absent: it carries a password and is never echoed
// back to the browser.
type postgresForm struct {
	Name           string
	Enabled        bool
	AlertEnabled   bool
	StuckMinutes   string
	BlockedMinutes string
	IgnoreApps     string
	Error          string
	Refusal        *pgmon.RightsError
}

func (h *Handler) postgresNew(w http.ResponseWriter, r *http.Request) {
	h.renderPostgresNew(w, r, http.StatusOK, postgresForm{
		Enabled: true, StuckMinutes: strconv.Itoa(store.DefaultPostgresStuckMinutes), BlockedMinutes: strconv.Itoa(store.DefaultPostgresBlockedMinutes),
		IgnoreApps: store.DefaultPostgresIgnoreApps,
	})
}

func (h *Handler) renderPostgresNew(w http.ResponseWriter, r *http.Request, status int, form postgresForm) {
	h.render(w, status, "postgres_new", "", h.newPage(r, "Add PostgreSQL server", "postgres", map[string]any{
		"Form": form, "Thresholds": pgmon.Thresholds, "Failures": pgmon.UnreachableAfter,
	}))
}

func (h *Handler) postgresTestNew(w http.ResponseWriter, r *http.Request) {
	h.postgresConnectionTest(w, r, nil)
}

func (h *Handler) postgresTestExisting(w http.ResponseWriter, r *http.Request) {
	if s, ok := h.postgresOr404(w, r); ok {
		h.postgresConnectionTest(w, r, &s.Target)
	}
}

func (h *Handler) postgresConnectionTest(w http.ResponseWriter, r *http.Request, target *store.PostgresTarget) {
	if !h.postgresParse(w, r) {
		return
	}
	data := map[string]any{"BackURL": postgresPath + "/new", "TargetName": strings.TrimSpace(r.PostFormValue("name"))}
	endpoint := strings.TrimSpace(r.PostFormValue("endpoint"))
	var err error
	if target != nil {
		data["BackURL"] = postgresPath + "/" + strconv.FormatInt(target.ID, 10) + "/edit"
		data["TargetName"] = target.Name
		if endpoint == "" {
			var plain []byte
			if plain, err = auth.Unseal(h.opts.EncryptionKey, target.Endpoint); err != nil {
				err = errors.New("The saved PostgreSQL URL could not be decrypted. Enter the URL again and save it.") //nolint:revive,staticcheck // shown as is
			}
			endpoint, data["UsedSaved"] = string(plain), err == nil
		}
	}
	if err == nil && endpoint == "" {
		err = errors.New("Enter a PostgreSQL URL to test the connection.") //nolint:revive,staticcheck // shown as is
	}
	if err == nil {
		var reading pgmon.Reading
		if reading, err = pgmon.Inspect(r.Context(), endpoint, pgmon.Want{Sizes: true, Tables: true}); err == nil {
			data["State"], data["Databases"] = reading.State, len(reading.Sizes)
		}
	}
	if err != nil {
		data["Failure"] = err.Error()
		var refusal *pgmon.RightsError
		if errors.As(err, &refusal) {
			data["Refusal"] = refusal
		}
	}
	part := ""
	if isHTMX(r) {
		part = "result"
	}
	h.render(w, http.StatusOK, "postgres_test", part, h.newPage(r, "PostgreSQL connection test", "postgres", data))
}

func (h *Handler) postgresTargetPage(w http.ResponseWriter, r *http.Request) {
	s, ok := h.postgresOr404(w, r)
	if !ok {
		return
	}
	ctx, id := r.Context(), s.Target.ID
	policy, err := h.retention(ctx)
	if err != nil {
		h.serverError(w, err)
		return
	}
	view := parseServerView(r, postgresPath, postgresPath+"/"+strconv.FormatInt(id, 10), postgresColumns)
	data := map[string]any{"Form": view, "Target": s.Target, "Badge": postgresStateOf(s.Target), "RetentionDays": policy.IssueDays}
	if s.State != nil {
		samples, err := h.store.PostgresSamples(ctx, id, postgresSampleLimit)
		if err != nil {
			h.serverError(w, err)
			return
		}
		days := int(view.Range.Window.Step * time.Duration(view.Range.Window.Steps) / (24 * time.Hour))
		sizes, err := h.store.PostgresSizes(ctx, id, days)
		if err != nil {
			h.serverError(w, err)
			return
		}
		points, err := h.store.PostgresTrend(ctx, view.Range.Window, id)
		if err != nil {
			h.serverError(w, err)
			return
		}
		data["State"], data["Samples"], data["Sizes"] = s.State, samples, sizes
		if points != nil {
			data["Charts"] = newPostgresServerCharts(points, s.State.MaxConnections, view.Range)
		}
	}
	pg := h.newPage(r, s.Target.Name, "postgres", data)
	if r.URL.Query().Get("saved") == "1" {
		pg.Flash = "PostgreSQL server saved."
	}
	h.render(w, http.StatusOK, "postgres_target", "", pg)
}

// postgresOr404 loads the server in the path. It writes the error response
// itself and returns false.
func (h *Handler) postgresOr404(w http.ResponseWriter, r *http.Request) (store.PostgresStatus, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		h.notFound(w, r)
		return store.PostgresStatus{}, false
	}
	s, err := h.store.PostgresStatus(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return s, false
	}
	if err != nil {
		h.serverError(w, err)
		return s, false
	}
	return s, true
}

// postgresEdit shows a server's settings and delete action.
func (h *Handler) postgresEdit(w http.ResponseWriter, r *http.Request) {
	s, ok := h.postgresOr404(w, r)
	if !ok {
		return
	}
	t := s.Target
	h.renderPostgresEdit(w, r, http.StatusOK, t, postgresForm{
		Name: t.Name, Enabled: t.Enabled, AlertEnabled: t.AlertEnabled, StuckMinutes: strconv.Itoa(t.StuckMinutes),
		BlockedMinutes: strconv.Itoa(t.BlockedMinutes), IgnoreApps: t.IgnoreApps,
	})
}

func (h *Handler) renderPostgresEdit(w http.ResponseWriter, r *http.Request, status int, t store.PostgresTarget, form postgresForm) {
	h.render(w, status, "postgres_edit", "", h.newPage(r, "Edit "+t.Name, "postgres", map[string]any{
		"Target": t, "Form": form, "Thresholds": pgmon.Thresholds, "Failures": pgmon.UnreachableAfter,
	}))
}

func (h *Handler) postgresParse(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		h.errorPage(w, r, http.StatusBadRequest, "The form could not be read.")
		return false
	}
	return true
}

func (h *Handler) postgresCreate(w http.ResponseWriter, r *http.Request) {
	if h.postgresParse(w, r) {
		h.postgresSave(w, r, nil)
	}
}

func (h *Handler) postgresUpdate(w http.ResponseWriter, r *http.Request) {
	if s, ok := h.postgresOr404(w, r); ok && h.postgresParse(w, r) {
		h.postgresSave(w, r, &s.Target)
	}
}

// postgresSave adds a server, or changes old. A new URL is only stored once a
// check with it has succeeded, so one of a user that could do damage never is.
func (h *Handler) postgresSave(w http.ResponseWriter, r *http.Request, old *store.PostgresTarget) {
	form := postgresForm{
		Name: strings.TrimSpace(r.PostFormValue("name")), Enabled: r.PostFormValue("enabled") == "1", AlertEnabled: r.PostFormValue("alert_enabled") == "1",
		StuckMinutes: strings.TrimSpace(r.PostFormValue("stuck_minutes")), BlockedMinutes: strings.TrimSpace(r.PostFormValue("blocked_minutes")),
		IgnoreApps: strings.TrimSpace(r.PostFormValue("ignore_apps")),
	}
	fail := func(status int, message string) {
		form.Error = message
		if old == nil {
			h.renderPostgresNew(w, r, status, form)
			return
		}
		h.renderPostgresEdit(w, r, status, *old, form)
	}
	target, message := form.target()
	if message != "" {
		fail(http.StatusUnprocessableEntity, message)
		return
	}
	statuses, err := h.store.PostgresStatuses(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	if old == nil && len(statuses) >= pgmon.MaxServers {
		fail(http.StatusUnprocessableEntity, fmt.Sprintf("Faultbox monitors at most %d PostgreSQL servers.", pgmon.MaxServers))
		return
	}
	if old != nil {
		target.ID = old.ID
	}
	endpoint := strings.TrimSpace(r.PostFormValue("endpoint"))
	var reading pgmon.Reading
	switch {
	case endpoint != "":
		reading, err = pgmon.Inspect(r.Context(), endpoint, pgmon.Want{Sizes: true, Tables: true})
		if err != nil {
			errors.As(err, &form.Refusal)
			fail(http.StatusUnprocessableEntity, err.Error()+" Nothing was saved.")
			return
		}
		if target.Endpoint, err = auth.Seal(h.opts.EncryptionKey, []byte(endpoint)); err != nil {
			h.serverError(w, err)
			return
		}
	case old == nil:
		fail(http.StatusUnprocessableEntity, "PostgreSQL URL is required.")
		return
	}
	id, err := h.store.SavePostgresTarget(r.Context(), target)
	switch {
	case errors.Is(err, store.ErrConflict):
		fail(http.StatusConflict, "A PostgreSQL server with that name already exists.")
		return
	case errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
		return
	case err != nil:
		h.serverError(w, err)
		return
	}
	if endpoint != "" && target.Enabled {
		// What was just read spares the wait for the first check.
		reading.State.At = time.Now().UTC()
		if err := h.store.RecordPostgresCheck(r.Context(), store.PostgresCheck{TargetID: id, State: reading.State, Sizes: reading.Sizes}); err != nil {
			h.logger.Error("store the first PostgreSQL check", "target_id", id, "error", err)
		}
	}
	action := "postgres_updated"
	if old == nil {
		action = "postgres_created"
	}
	h.audit(r, action, target.Name, "")
	h.logger.Info("PostgreSQL monitoring target saved", "target_id", id, "user_id", h.userID(r))
	http.Redirect(w, r, postgresPath+"/"+strconv.FormatInt(id, 10)+"?saved=1", http.StatusSeeOther)
}

// target reads the form, or says what is wrong with it.
func (f *postgresForm) target() (store.PostgresTarget, string) {
	t := store.PostgresTarget{Enabled: f.Enabled, AlertEnabled: f.AlertEnabled}
	var err error
	if t.Name, err = store.NormalizeRedisName(f.Name); err != nil {
		return t, "Server name is required and must be at most 100 characters."
	}
	f.Name = t.Name
	minutes := func(s string) (int, bool) {
		n, err := strconv.Atoi(s)
		return n, err == nil && n >= 0 && n <= postgresMaxMinutes
	}
	var ok bool
	if t.StuckMinutes, ok = minutes(f.StuckMinutes); !ok {
		return t, "The limit for open transactions must be 0 to 1440 minutes."
	}
	if t.BlockedMinutes, ok = minutes(f.BlockedMinutes); !ok {
		return t, "The limit for blocked queries must be 0 to 1440 minutes."
	}
	if len([]rune(f.IgnoreApps)) > postgresMaxIgnore || strings.ContainsFunc(f.IgnoreApps, unicode.IsControl) {
		return t, "The applications to ignore must be one line of at most 300 characters."
	}
	t.IgnoreApps = f.IgnoreApps
	return t, ""
}

func (h *Handler) postgresDelete(w http.ResponseWriter, r *http.Request) {
	s, ok := h.postgresOr404(w, r)
	if !ok {
		return
	}
	if err := h.store.DeletePostgresTarget(r.Context(), s.Target.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.notFound(w, r)
			return
		}
		h.serverError(w, err)
		return
	}
	h.logger.Info("PostgreSQL monitoring target deleted", "target_id", s.Target.ID, "user_id", h.userID(r))
	h.audit(r, "postgres_deleted", s.Target.Name, "")
	http.Redirect(w, r, postgresPath+"?done=deleted", http.StatusSeeOther)
}
