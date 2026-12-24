package dashboard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/redismon"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	redisPath       = "/redis"
	redisWarnAt     = int64(80) // percent of maxmemory: the first alert threshold
	redisCheckLimit = 12        // checks listed on a server's page: the last hour
)

// redisRange is a choice of time range on the Redis pages.
type redisRange struct {
	Value  string // in the URL
	Label  string // on the control
	Text   string // in a sentence: "in the last 24 hours"
	Per    string // what one point of the charts covers
	Window store.RedisWindow
	scale  chartScale
}

// redisRanges lists the choices. The first one is the default: these pages are
// mostly about now. The figures are levels, not counts, so their steps are
// finer than the other pages'.
var redisRanges = []redisRange{
	{"24h", "24 hours", "24 hours", "half hour", store.RedisWindow{Step: 30 * time.Minute, Steps: 48},
		chartScale{tip: "Mon 15:04 UTC", row: "2006-01-02 15:04", label: "15:04", unit: "From (UTC)", every: 12}},
	{"7d", "7 days", "7 days", "3 hours", store.RedisWindow{Step: 3 * time.Hour, Steps: 56},
		chartScale{tip: "Mon 2 Jan 15:04 UTC", row: "2006-01-02 15:04", label: "2 Jan", unit: "From (UTC)", every: 8}},
	{"30d", "30 days", "30 days", "12 hours", store.RedisWindow{Step: 12 * time.Hour, Steps: 60},
		chartScale{tip: "Mon 2 Jan 15:04 UTC", row: "2006-01-02 15:04", label: "2 Jan", unit: "From (UTC)", every: 14}},
}

// The columns of the servers table that no other table has.
const (
	sortRedisLimit   store.StatsSort = "limit"
	sortRedisClients store.StatsSort = "clients"
	sortRedisKeys    store.StatsSort = "keys"
	sortRedisUptime  store.StatsSort = "uptime"
)

// redisColumns are the servers table's columns. Failing servers come first
// until another one is chosen, and then the fullest.
var redisColumns = []sortColumn{
	{Sort: store.SortName, Label: "Server", Text: true},
	{Sort: store.SortState, Label: "Status", Class: "hide-sm", Title: "Failing first, then the fullest"},
	{Sort: store.SortMemory, Label: "Memory", Class: "num"},
	{Sort: sortRedisLimit, Label: "Of limit", Title: "The share of maxmemory in use"},
	{Label: "Trend", Class: "wide-col", Title: "Its memory in this time range"},
	{Sort: sortRedisClients, Label: "Clients", Class: "num hide-sm", Title: "Connected clients"},
	{Sort: sortRedisKeys, Label: "Keys", Class: "num hide-sm", Title: "Across all databases"},
	{Sort: sortRedisUptime, Label: "Uptime", Class: "wide-col"},
}

// redisView is what the list or a server's page shows, from the query string.
type redisView struct {
	path  string
	Range redisRange
	sortOrder
}

func parseRedisView(r *http.Request, path string) redisView {
	v := redisView{path: path, Range: redisRanges[0]}
	for _, rg := range redisRanges {
		if rg.Value == r.URL.Query().Get("range") {
			v.Range = rg
		}
	}
	return v
}

func (v redisView) url() string {
	order := map[string]string{}
	v.addTo(order, redisColumns, store.SortState)
	q := url.Values{}
	for name, value := range order {
		q.Set(name, value)
	}
	if v.Range.Value != redisRanges[0].Value {
		q.Set("range", v.Range.Value)
	}
	if enc := q.Encode(); enc != "" {
		return v.path + "?" + enc
	}
	return v.path
}

// Ranges lists the time ranges; RangeURL changes to one.
func (v redisView) Ranges() []redisRange { return redisRanges }

// RangeURL changes the time range.
func (v redisView) RangeURL(rg redisRange) string { v.Range = rg; return v.url() }

// LongestURL changes to the longest range; Longest reports whether it is set.
func (v redisView) LongestURL() string { return v.RangeURL(redisRanges[len(redisRanges)-1]) }

// Longest reports whether there is no longer range to look at.
func (v redisView) Longest() bool { return v.Range.Value == redisRanges[len(redisRanges)-1].Value }

// Columns lists the servers table's columns.
func (v redisView) Columns() []sortColumn { return redisColumns }

// SortURL orders the servers by a column, or reverses the order.
func (v redisView) SortURL(c sortColumn) string { v.sortOrder = v.by(c); return v.url() }

// ServerURL links to a server's page in the same time range.
func (v redisView) ServerURL(id int64) string {
	return redisView{path: redisPath + "/" + strconv.FormatInt(id, 10), Range: v.Range}.url()
}

// ListURL links back to the list in the same time range.
func (v redisView) ListURL() string { return redisView{path: redisPath, Range: v.Range}.url() }

// redisForm holds the values a Redis form re-renders with after a failed
// save. The endpoint is deliberately absent: a URL may carry a password and
// is never echoed back to the browser.
type redisForm struct {
	Name         string
	Enabled      bool
	AlertEnabled bool
	Error        string
}

// redisState is the one-word health shown beside a server.
type redisState struct {
	Label string
	Badge string
}

func redisStateOf(t store.RedisTarget) redisState {
	switch {
	case !t.Enabled:
		return redisState{Label: "Paused", Badge: "badge"}
	case t.LastError != "":
		return redisState{Label: "Failing", Badge: "badge badge-off"}
	case t.LastChecked.IsZero():
		return redisState{Label: "Waiting", Badge: "badge badge-info"}
	}
	return redisState{Label: "Healthy", Badge: "badge badge-ok"}
}

type redisRow struct {
	store.RedisStatus
	State redisState
	Spark string // memory used in the time range
}

// urgency orders the server list: failing checks first, then the fullest
// servers, and paused ones last.
func (r redisRow) urgency() int64 {
	switch {
	case !r.Target.Enabled:
		return -1
	case r.Target.LastError != "":
		return math.MaxInt64
	case r.Latest == nil || r.Latest.MaxMemory <= 0:
		return 0
	}
	return r.Latest.UsedMemory * 1000 / r.Latest.MaxMemory
}

// redisFigures are the columns that order by a figure of the last check.
var redisFigures = map[store.StatsSort]func(store.RedisSample) int64{
	store.SortMemory: func(s store.RedisSample) int64 { return s.UsedMemory },
	sortRedisLimit: func(s store.RedisSample) int64 {
		if s.MaxMemory <= 0 {
			return -1
		}
		return s.UsedMemory * 1000 / s.MaxMemory
	},
	sortRedisClients: func(s store.RedisSample) int64 { return s.ConnectedClients },
	sortRedisKeys:    func(s store.RedisSample) int64 { return s.KeyCount },
	sortRedisUptime:  func(s store.RedisSample) int64 { return s.UptimeSeconds },
}

// sortRedisRows orders the servers. Ones without the figure come last either
// way, and equal ones keep the default order.
func sortRedisRows(rows []redisRow, o sortOrder) {
	figure := redisFigures[o.Sort]
	slices.SortStableFunc(rows, func(a, b redisRow) int {
		urgency := cmp.Compare(b.urgency(), a.urgency())
		by := 0
		switch {
		case o.Sort == store.SortName:
			by = cmp.Compare(strings.ToLower(a.Target.Name), strings.ToLower(b.Target.Name))
		case figure == nil:
			by = -urgency
		default:
			av, bv := int64(-1), int64(-1)
			if a.Latest != nil {
				av = figure(*a.Latest)
			}
			if b.Latest != nil {
				bv = figure(*b.Latest)
			}
			if (av < 0) != (bv < 0) {
				return cmp.Compare(bv, av)
			}
			by = cmp.Compare(av, bv)
		}
		if !o.Asc {
			by = -by
		}
		return cmp.Or(by, urgency)
	})
}

// redisSummary is the present state: the last successful check of every
// monitored server.
type redisSummary struct {
	Total, Failing, Paused, Waiting int
	UsedMemory, Clients, Keys       int64
	Limited                         bool // a server has a maxmemory limit
	Percent                         int64
	Fullest                         string // the server Percent is about
	Warned                          int    // servers past the first alert threshold
	Peak                            int64  // the most memory of all together in the time range
}

func (sum *redisSummary) add(r redisRow) {
	sum.Total++
	switch r.State.Label {
	case "Failing":
		sum.Failing++
	case "Paused":
		sum.Paused++
	case "Waiting":
		sum.Waiting++
	}
	if r.Latest == nil || !r.Target.Enabled {
		return
	}
	sum.UsedMemory += r.Latest.UsedMemory
	sum.Clients += r.Latest.ConnectedClients
	sum.Keys += r.Latest.KeyCount
	if r.Latest.MaxMemory > 0 {
		pct := r.Latest.Percent()
		if !sum.Limited || pct > sum.Percent {
			sum.Limited, sum.Percent, sum.Fullest = true, pct, r.Target.Name
		}
		if pct >= redisWarnAt {
			sum.Warned++
		}
	}
}

// redisStep is one step of the time range for all monitored servers together.
type redisStep struct {
	At              time.Time
	Checked, Known  int // servers checked in this step, and in it or before
	Memory, Clients int64
	Limited         bool
	Percent         int64
	Fullest         string
}

// redisSteps adds up the servers. One that wasn't checked in a step counts
// with its last figures, or the total would dip whenever a check fails.
func redisSteps(rows []redisRow, trends map[int64][]store.RedisPoint) []redisStep {
	var out []redisStep
	for _, r := range rows {
		points := trends[r.Target.ID]
		if points == nil || !r.Target.Enabled {
			continue
		}
		if out == nil {
			out = make([]redisStep, len(points))
		}
		var last store.RedisPoint
		for i, p := range points {
			s := &out[i]
			s.At = p.At
			if p.Checks > 0 {
				last = p
				s.Checked++
				if p.MaxMemory > 0 && (!s.Limited || p.Percent > s.Percent) {
					s.Limited, s.Percent, s.Fullest = true, p.Percent, r.Target.Name
				}
			}
			if last.Checks > 0 {
				s.Known++
				s.Memory += last.UsedMemory
				s.Clients += last.Clients
			}
		}
	}
	return out
}

// redisSpark draws a server's memory, repeating the last figure where a check
// is missing. It is empty until there are two figures.
func redisSpark(points []store.RedisPoint) string {
	var values []int64
	for _, p := range points {
		switch {
		case p.Checks > 0:
			values = append(values, p.UsedMemory)
		case len(values) > 0:
			values = append(values, values[len(values)-1])
		}
	}
	if len(values) < 2 {
		return ""
	}
	return sparkline(values)
}

func (h *Handler) redisPage(w http.ResponseWriter, r *http.Request) {
	view := parseRedisView(r, redisPath)
	view.sortOrder = parseSortOrder(r.URL.Query(), redisColumns, store.SortState)
	statuses, err := h.store.RedisStatuses(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	var trends map[int64][]store.RedisPoint
	if len(statuses) > 0 {
		if trends, err = h.store.RedisTrends(r.Context(), view.Range.Window, 0); err != nil {
			h.serverError(w, err)
			return
		}
	}
	rows := make([]redisRow, 0, len(statuses))
	var sum redisSummary
	for _, s := range statuses {
		row := redisRow{RedisStatus: s, State: redisStateOf(s.Target), Spark: redisSpark(trends[s.Target.ID])}
		rows = append(rows, row)
		sum.add(row)
	}
	sortRedisRows(rows, view.sortOrder)
	data := map[string]any{"Form": view, "Rows": rows, "WarnAt": redisWarnAt}
	if steps := redisSteps(rows, trends); steps != nil {
		for _, s := range steps {
			sum.Peak = max(sum.Peak, s.Memory)
		}
		data["Charts"] = true
		data["MemoryChart"], data["FullestChart"], data["ClientsChart"] = newRedisCharts(steps, view.Range)
	}
	data["Summary"] = sum
	pg := h.newPage(r, "Redis", "redis", data)
	if r.URL.Query().Get("done") == "deleted" {
		pg.Flash = "Redis server and its samples deleted."
	}
	h.render(w, http.StatusOK, "redis", "", pg)
}

func (h *Handler) redisNew(w http.ResponseWriter, r *http.Request) {
	h.renderRedisNew(w, r, http.StatusOK, redisForm{Enabled: true})
}

func (h *Handler) renderRedisNew(w http.ResponseWriter, r *http.Request, status int, form redisForm) {
	h.render(w, status, "redis_new", "", h.newPage(r, "Add Redis server", "redis", map[string]any{
		"Form": form, "Thresholds": redismon.AlertThresholds,
	}))
}

func (h *Handler) redisTestNew(w http.ResponseWriter, r *http.Request) {
	h.redisConnectionTest(w, r, 0)
}

func (h *Handler) redisTestExisting(w http.ResponseWriter, r *http.Request) {
	id, ok := redisPathID(r)
	if !ok {
		h.notFound(w, r)
		return
	}
	h.redisConnectionTest(w, r, id)
}

func (h *Handler) redisConnectionTest(w http.ResponseWriter, r *http.Request, targetID int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		h.errorPage(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	endpoint := strings.TrimSpace(r.PostFormValue("endpoint"))
	backURL := "/redis/new"
	targetName := strings.TrimSpace(r.PostFormValue("name"))
	usedSaved := false
	if targetID > 0 {
		backURL = "/redis/" + strconv.FormatInt(targetID, 10) + "/edit"
		target, err := h.store.RedisTarget(r.Context(), targetID)
		if errors.Is(err, store.ErrNotFound) {
			h.notFound(w, r)
			return
		}
		if err != nil {
			h.serverError(w, err)
			return
		}
		if targetName == "" {
			targetName = target.Name
		}
		if endpoint == "" {
			plain, err := auth.Unseal(h.opts.EncryptionKey, target.Endpoint)
			if err != nil {
				h.redisTestResult(w, r, backURL, targetName, false, store.RedisSample{},
					"The saved Redis URL could not be decrypted. Enter the URL again and save it.")
				return
			}
			endpoint, usedSaved = string(plain), true
		}
	}
	if endpoint == "" {
		h.redisTestResult(w, r, backURL, targetName, false, store.RedisSample{}, "Enter a Redis URL to test the connection.")
		return
	}
	if err := checkRedisEndpoint(endpoint); err != nil {
		h.redisTestResult(w, r, backURL, targetName, usedSaved, store.RedisSample{}, redismon.Reason(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	sample, err := redismon.ReadInfo(ctx, endpoint)
	h.redisTestResult(w, r, backURL, targetName, usedSaved, sample, redismon.Reason(err))
}

func (h *Handler) redisTestResult(w http.ResponseWriter, r *http.Request, backURL, targetName string, usedSaved bool, sample store.RedisSample, failure string) {
	pg := h.newPage(r, "Redis connection test", "redis", map[string]any{
		"BackURL": backURL, "TargetName": targetName, "Sample": sample, "Failure": failure, "UsedSaved": usedSaved,
	})
	if isHTMX(r) {
		h.render(w, http.StatusOK, "redis_test", "result", pg)
		return
	}
	h.render(w, http.StatusOK, "redis_test", "", pg)
}

func (h *Handler) redisTargetPage(w http.ResponseWriter, r *http.Request) {
	id, ok := redisPathID(r)
	if !ok {
		h.notFound(w, r)
		return
	}
	pg, ok := h.redisTargetData(w, r, id)
	if !ok {
		return
	}
	if r.URL.Query().Get("saved") == "1" {
		pg.Flash = "Redis server saved."
	}
	h.render(w, http.StatusOK, "redis_target", "", pg)
}

// redisTargetData loads everything the server page shows. It writes the
// error response itself and returns false.
func (h *Handler) redisTargetData(w http.ResponseWriter, r *http.Request, id int64) (page, bool) {
	ctx := r.Context()
	target, ok := h.redisTargetOr404(w, r, id)
	if !ok {
		return page{}, false
	}
	policy, err := h.retention(ctx)
	if err != nil {
		h.serverError(w, err)
		return page{}, false
	}
	checks, err := h.store.RedisSamples(ctx, id, redisCheckLimit)
	if err != nil {
		h.serverError(w, err)
		return page{}, false
	}
	view := parseRedisView(r, redisPath+"/"+strconv.FormatInt(id, 10))
	data := map[string]any{
		"Form": view, "Target": target, "State": redisStateOf(target), "Checks": checks, "CheckLimit": redisCheckLimit,
		"RetentionDays": policy.IssueDays,
	}
	if len(checks) > 0 {
		trends, err := h.store.RedisTrends(ctx, view.Range.Window, id)
		if err != nil {
			h.serverError(w, err)
			return page{}, false
		}
		data["Latest"] = checks[0]
		if points := trends[id]; points != nil {
			data["Charts"] = newRedisServerCharts(points, checks[0].MaxMemory, view.Range)
		}
	}
	return h.newPage(r, target.Name, "redis", data), true
}

func (h *Handler) redisTargetOr404(w http.ResponseWriter, r *http.Request, id int64) (store.RedisTarget, bool) {
	target, err := h.store.RedisTarget(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return target, false
	}
	if err != nil {
		h.serverError(w, err)
		return target, false
	}
	return target, true
}

// redisEdit shows a server's settings and delete action.
func (h *Handler) redisEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := redisPathID(r)
	if !ok {
		h.notFound(w, r)
		return
	}
	h.renderRedisEdit(w, r, http.StatusOK, id, nil)
}

// renderRedisEdit renders the edit page. When form is not nil, it shows
// those values and their error instead of the saved settings.
func (h *Handler) renderRedisEdit(w http.ResponseWriter, r *http.Request, status int, id int64, form *redisForm) {
	target, ok := h.redisTargetOr404(w, r, id)
	if !ok {
		return
	}
	f := redisForm{Name: target.Name, Enabled: target.Enabled, AlertEnabled: target.AlertEnabled}
	if form != nil {
		f = *form
	}
	h.render(w, status, "redis_edit", "", h.newPage(r, "Edit "+target.Name, "redis", map[string]any{
		"Target": target, "Form": f, "Thresholds": redismon.AlertThresholds,
	}))
}

func (h *Handler) redisSave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		h.errorPage(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	id := int64(0)
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = redisPathID(r); !ok {
			h.notFound(w, r)
			return
		}
	}
	form := redisForm{
		Name:         strings.TrimSpace(r.PostFormValue("name")),
		Enabled:      r.PostFormValue("enabled") == "1",
		AlertEnabled: r.PostFormValue("alert_enabled") == "1",
	}
	fail := func(status int, message string) {
		form.Error = message
		if id == 0 {
			h.renderRedisNew(w, r, status, form)
			return
		}
		h.renderRedisEdit(w, r, status, id, &form)
	}
	name, err := store.NormalizeRedisName(form.Name)
	if err != nil {
		fail(http.StatusUnprocessableEntity, "Server name is required and must be at most 100 characters.")
		return
	}
	form.Name = name
	endpoint := strings.TrimSpace(r.PostFormValue("endpoint"))
	var sealed []byte
	if endpoint != "" {
		if err := checkRedisEndpoint(endpoint); err != nil {
			fail(http.StatusUnprocessableEntity, redismon.Reason(err))
			return
		}
		sealed, err = auth.Seal(h.opts.EncryptionKey, []byte(endpoint))
		if err != nil {
			h.serverError(w, err)
			return
		}
	} else if id == 0 {
		fail(http.StatusUnprocessableEntity, "Redis URL is required.")
		return
	}
	savedID, err := h.store.SaveRedisTarget(r.Context(), store.RedisTarget{
		ID: id, Name: name, Endpoint: sealed, Enabled: form.Enabled, AlertEnabled: form.AlertEnabled,
	})
	switch {
	case errors.Is(err, store.ErrConflict):
		fail(http.StatusConflict, "A Redis server with that name already exists.")
		return
	case errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
		return
	case err != nil:
		h.serverError(w, err)
		return
	}
	action := "redis_updated"
	if id == 0 {
		id, action = savedID, "redis_created"
	}
	h.audit(r, action, name, "")
	h.logger.Info("Redis monitoring target saved", "target_id", id, "user_id", h.userID(r))
	http.Redirect(w, r, "/redis/"+strconv.FormatInt(id, 10)+"?saved=1", http.StatusSeeOther)
}

func (h *Handler) redisDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := redisPathID(r)
	if !ok {
		h.notFound(w, r)
		return
	}
	target, ok := h.redisTargetOr404(w, r, id)
	if !ok {
		return
	}
	if err := h.store.DeleteRedisTarget(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.notFound(w, r)
			return
		}
		h.serverError(w, err)
		return
	}
	h.logger.Info("Redis monitoring target deleted", "target_id", id, "user_id", h.userID(r))
	h.audit(r, "redis_deleted", target.Name, "")
	http.Redirect(w, r, "/redis?done=deleted", http.StatusSeeOther)
}

func redisPathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// checkRedisEndpoint applies the size bound and URL rules shared by saving
// and testing a server.
func checkRedisEndpoint(raw string) error {
	if len(raw) > 2048 {
		return errors.New("the Redis URL must be at most 2048 bytes")
	}
	return validateRedisEndpoint(raw)
}

func validateRedisEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" || u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" {
		return errors.New("enter a Redis URL such as redis://:password@redis:6379/0 (use rediss:// for TLS)")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("the Redis URL port must be between 1 and 65535")
		}
	}
	if u.User != nil {
		if _, hasPassword := u.User.Password(); u.User.Username() != "" && !hasPassword {
			return errors.New("a Redis ACL username must be supplied with a password")
		}
	}
	if path := strings.TrimPrefix(u.Path, "/"); path != "" {
		if db, err := strconv.Atoi(path); err != nil || db < 0 {
			return errors.New("the Redis URL path must be a database number")
		}
	}
	return nil
}

// newRedisCharts draws the memory of all servers, the fullest one and the
// connected clients.
func newRedisCharts(steps []redisStep, rg redisRange) (memory, fullest, clients BarChart) {
	mem, full, conns := make([]linePoint, len(steps)), make([]linePoint, len(steps)), make([]linePoint, len(steps))
	for i, s := range steps {
		if s.Checked == 0 {
			none := linePoint{At: s.At, Tip: "No checks"}
			mem[i], full[i], conns[i] = none, none, none
			continue
		}
		note := ""
		if s.Checked < s.Known {
			note = fmt.Sprintf(" · %d of %d servers checked", s.Checked, s.Known)
		}
		mem[i] = linePoint{At: s.At, Value: s.Memory, Row: mebibytes(s.Memory), Tip: humanBytes(s.Memory) + note, Any: true}
		conns[i] = linePoint{At: s.At, Value: s.Clients, Row: s.Clients, Tip: plural(int(s.Clients), "client") + note, Any: true}
		full[i] = linePoint{At: s.At, Tip: "No server with a limit"}
		if s.Limited {
			full[i] = linePoint{At: s.At, Value: s.Percent, Row: s.Percent, Tip: fmt.Sprintf("%d%% · %s", s.Percent, s.Fullest), Any: true}
		}
	}
	title := ", highest per " + rg.Per + ", last " + rg.Text
	memory, _ = newLineChart("Memory of all Redis servers"+title, mem, Series{Name: "Memory (MiB)", Class: "series-1"}, rg.scale, 0, bytesScale, axisBytes)
	fullest, _ = newLineChart("Memory limit in use on the fullest Redis server"+title, full, Series{Name: "Of limit (%)", Class: "series-1"}, rg.scale, 0, percentScale, axisPercent)
	clients, _ = newLineChart("Clients of all Redis servers"+title, conns, Series{Name: "Clients", Class: "series-1"}, rg.scale, 0, niceScale, compact)
	return memory, fullest, clients
}

// redisServerCharts are the charts of a server's page, with the highest
// figures in them.
type redisServerCharts struct {
	Memory, Clients, Keys             BarChart
	PeakMemory, PeakClients, PeakKeys int64
	LimitDrawn                        bool
}

func newRedisServerCharts(points []store.RedisPoint, limit int64, rg redisRange) redisServerCharts {
	var out redisServerCharts
	mem, conns, keys := make([]linePoint, len(points)), make([]linePoint, len(points)), make([]linePoint, len(points))
	for i, p := range points {
		if p.Checks == 0 {
			none := linePoint{At: p.At, Tip: "No checks"}
			mem[i], conns[i], keys[i] = none, none, none
			continue
		}
		out.PeakMemory, out.PeakClients, out.PeakKeys = max(out.PeakMemory, p.UsedMemory), max(out.PeakClients, p.Clients), max(out.PeakKeys, p.Keys)
		tip := humanBytes(p.UsedMemory)
		if p.MaxMemory > 0 {
			tip += fmt.Sprintf(" · %d%% of %s", p.Percent, humanBytes(p.MaxMemory))
		}
		mem[i] = linePoint{At: p.At, Value: p.UsedMemory, Row: mebibytes(p.UsedMemory), Tip: tip, Any: true}
		conns[i] = linePoint{At: p.At, Value: p.Clients, Row: p.Clients, Tip: plural(int(p.Clients), "client"), Any: true}
		keys[i] = linePoint{At: p.At, Value: p.Keys, Row: p.Keys, Tip: plural(int(p.Keys), "key"), Any: true}
	}
	title := ", highest per " + rg.Per + ", last " + rg.Text
	out.Memory, out.LimitDrawn = newLineChart("Redis memory used"+title, mem, Series{Name: "Memory (MiB)", Class: "series-1"}, rg.scale, limit, bytesScale, axisBytes)
	out.Clients, _ = newLineChart("Connected Redis clients"+title, conns, Series{Name: "Clients", Class: "series-1"}, rg.scale, 0, niceScale, compact)
	out.Keys, _ = newLineChart("Redis keys"+title, keys, Series{Name: "Keys", Class: "series-1"}, rg.scale, 0, niceScale, compact)
	return out
}

func mebibytes(n int64) int64 { return (n + 1<<19) >> 20 }

// axisBytes is humanBytes without a needless decimal.
func axisBytes(n int64) string { return strings.Replace(humanBytes(n), ".0 ", " ", 1) }

func axisPercent(n int64) string { return strconv.FormatInt(n, 10) + "%" }

func percentScale(int64) (top, step int64) { return 100, 25 }
