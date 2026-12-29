package dashboard

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/internal/tsmon"
)

const (
	typesensePath        = "/typesense"
	typesenseSampleLimit = 12       // 5-minute steps listed on a server's page: the last hour
	typesenseMaxMemory   = 16 << 20 // MiB
	typesenseMaxSlow     = 60_000   // ms
)

// The columns of the servers table that no other table has.
const (
	sortTypesenseMemory   store.StatsSort = "memory"
	sortTypesenseDisk     store.StatsSort = "disk"
	sortTypesenseSearches store.StatsSort = "searches"
	sortTypesenseTime     store.StatsSort = "time"
)

var typesenseColumns = []sortColumn{
	{Sort: store.SortName, Label: "Server", Text: true},
	{Sort: store.SortState, Label: "Status", Class: "hide-sm", Title: "Failing and unhealthy first, then the fullest"},
	{Sort: sortTypesenseMemory, Label: "Memory", Title: "The share in use"},
	{Label: "Trend", Class: "wide-col", Title: "Its memory in this time range"},
	{Sort: sortTypesenseDisk, Label: "Disk", Class: "hide-sm", Title: "The share in use"},
	{Sort: sortTypesenseSearches, Label: "Searches / s", Class: "num hide-sm", Title: "In the 10 seconds before the last check"},
	{Sort: sortTypesenseTime, Label: "Search time", Class: "num hide-sm", Title: "Average in the 10 seconds before the last check"},
}

// typesenseProblem is what a page says about a server that answers but isn't
// healthy.
type typesenseProblem struct {
	Label string
	Text  string // what it means and what to do
	Bad   bool   // rather than a passing state
}

var typesenseProblems = map[string]typesenseProblem{
	store.TypesenseOutOfMemory: {"Out of memory", "Typesense refuses new and changed records. Searches still work. Give the server more memory, or remove records or searched fields.", true},
	store.TypesenseOutOfDisk:   {"Out of disk", "Typesense refuses new and changed records. Searches still work. Free some disk space or add more.", true},
	store.TypesenseNoLeader:    {"No leader", "This node's cluster can't agree on a leader, so records can't be added or changed. Check that more than half of the nodes run and reach each other.", true},
	store.TypesenseNotReady:    {"Not ready", "Typesense is loading its data or lags behind, so it may refuse searches. After a restart with a large index this can take a while.", false},
}

func typesenseStateOf(s store.TypesenseStatus) serverState {
	switch {
	case !s.Target.Enabled:
		return serverState{Label: "Paused", Badge: "badge"}
	case s.Target.LastError != "":
		return serverState{Label: "Failing", Badge: "badge badge-off"}
	case s.State == nil:
		return serverState{Label: "Waiting", Badge: "badge badge-info"}
	case s.State.Problem != "":
		p := typesenseProblems[s.State.Problem]
		if p.Bad {
			return serverState{Label: p.Label, Badge: "badge badge-off"}
		}
		return serverState{Label: p.Label, Badge: "badge badge-warn"}
	}
	return serverState{Label: "Healthy", Badge: "badge badge-ok"}
}

type typesenseRow struct {
	store.TypesenseStatus
	Badge serverState
	Spark string // memory in the time range
}

func (r typesenseRow) unhealthy() bool {
	return r.Target.Enabled && r.Target.LastError == "" && r.State != nil && r.State.Problem != ""
}

// urgency orders the server list: failing checks first, then unhealthy ones,
// then the fullest, and paused ones last.
func (r typesenseRow) urgency() int64 {
	switch {
	case !r.Target.Enabled:
		return -2
	case r.Target.LastError != "":
		return math.MaxInt64
	case r.unhealthy():
		return math.MaxInt64 - 1
	}
	return max(r.MemoryPercent(), r.DiskPercent())
}

// typesenseFigures are the columns that order by a figure of the last check.
var typesenseFigures = map[store.StatsSort]func(typesenseRow) int64{
	sortTypesenseMemory:   func(r typesenseRow) int64 { return r.MemoryPercent() },
	sortTypesenseDisk:     func(r typesenseRow) int64 { return r.DiskPercent() },
	sortTypesenseSearches: func(r typesenseRow) int64 { return r.State.SearchRate },
	sortTypesenseTime:     func(r typesenseRow) int64 { return r.State.SearchUs },
}

func sortTypesenseRows(rows []typesenseRow, o sortOrder) {
	figure := typesenseFigures[o.Sort]
	sortServers(rows, o, serverOrder[typesenseRow]{
		name: func(r typesenseRow) string { return r.Target.Name }, urgency: typesenseRow.urgency,
		figure: func(r typesenseRow) (int64, bool) {
			if r.State == nil || figure == nil {
				return 0, false
			}
			n := figure(r)
			return max(0, n), n >= 0
		},
		known: figure != nil,
	})
}

// typesenseSummary is the present state: the last answered check of every
// monitored server.
type typesenseSummary struct {
	Total, Failing, Unhealthy, Paused, Waiting int
	Memory, Disk                               int64 // percent, of the fullest; -1 if unknown
	MemoryOf, DiskOf                           string
	Warned                                     int   // servers past the first alert threshold of either
	Searches, PeakSearches                     int64 // -1 if no server said
}

func newTypesenseSummary() typesenseSummary {
	return typesenseSummary{Memory: -1, Disk: -1, Searches: -1, PeakSearches: -1}
}

func (sum *typesenseSummary) add(r typesenseRow) {
	sum.Total++
	switch {
	case !r.Target.Enabled:
		sum.Paused++
		return
	case r.Target.LastError != "":
		sum.Failing++
	case r.unhealthy():
		sum.Unhealthy++
	}
	if r.State == nil {
		if r.Target.LastError == "" {
			sum.Waiting++
		}
		return
	}
	memory, disk := r.MemoryPercent(), r.DiskPercent()
	if memory > sum.Memory {
		sum.Memory, sum.MemoryOf = memory, r.Target.Name
	}
	if disk > sum.Disk {
		sum.Disk, sum.DiskOf = disk, r.Target.Name
	}
	if max(memory, disk) >= tsmon.Thresholds[0] {
		sum.Warned++
	}
	if r.Target.LastError == "" && r.State.SearchRate >= 0 { // an old figure isn't what is searched now
		sum.Searches = max(0, sum.Searches) + r.State.SearchRate
	}
}

// typesenseStep is one step of the time range for all monitored servers
// together. Memory and Disk are the fullest server's, -1 if unknown.
type typesenseStep struct {
	At               time.Time
	Checked, Known   int // servers checked in this step, and in it or before
	Memory, Disk     int64
	MemoryOf, DiskOf string
	Searches         int64 // -1 if no server said
}

func typesenseSteps(rows []typesenseRow, trends map[int64][]store.TypesensePoint) []typesenseStep {
	var out []typesenseStep
	for _, r := range rows {
		points := trends[r.Target.ID]
		if points == nil || !r.Target.Enabled {
			continue
		}
		if out == nil {
			out = make([]typesenseStep, len(points))
			for i := range out {
				out[i] = typesenseStep{At: points[i].At, Memory: -1, Disk: -1, Searches: -1}
			}
		}
		known := false
		for i, p := range points {
			s := &out[i]
			if p.Checks > 0 {
				known = true
				s.Checked++
				if p.MemoryPercent > s.Memory {
					s.Memory, s.MemoryOf = p.MemoryPercent, r.Target.Name
				}
				if p.DiskPercent > s.Disk {
					s.Disk, s.DiskOf = p.DiskPercent, r.Target.Name
				}
				if p.SearchRate >= 0 {
					s.Searches = max(0, s.Searches) + p.SearchRate
				}
			}
			if known {
				s.Known++
			}
		}
	}
	return out
}

func (h *Handler) typesensePage(w http.ResponseWriter, r *http.Request) {
	view := parseServerView(r, typesensePath, typesensePath, typesenseColumns)
	view.sortOrder = parseSortOrder(r.URL.Query(), typesenseColumns, store.SortState)
	statuses, err := h.store.TypesenseStatuses(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	var trends map[int64][]store.TypesensePoint
	if len(statuses) > 0 {
		if trends, err = h.store.TypesenseTrends(r.Context(), view.Range.Window); err != nil {
			h.serverError(w, err)
			return
		}
	}
	rows := make([]typesenseRow, 0, len(statuses))
	sum := newTypesenseSummary()
	for _, s := range statuses {
		memory := make([]int64, len(trends[s.Target.ID]))
		for i, p := range trends[s.Target.ID] {
			if memory[i] = p.MemoryPercent; p.Checks == 0 {
				memory[i] = -1
			}
		}
		row := typesenseRow{TypesenseStatus: s, Badge: typesenseStateOf(s), Spark: serverSpark(memory)}
		rows = append(rows, row)
		sum.add(row)
	}
	sortTypesenseRows(rows, view.sortOrder)
	data := map[string]any{"Form": view, "Rows": rows, "WarnAt": tsmon.Thresholds[0]}
	if steps := typesenseSteps(rows, trends); steps != nil {
		for _, s := range steps {
			sum.PeakSearches = max(sum.PeakSearches, s.Searches)
		}
		data["Charts"] = true
		data["MemoryChart"], data["DiskChart"], data["SearchChart"] = newTypesenseCharts(steps, view.Range)
	}
	data["Summary"] = sum
	pg := h.newPage(r, "Typesense", "typesense", data)
	if r.URL.Query().Get("done") == "deleted" {
		pg.Flash = "Typesense server and its history deleted."
	}
	h.render(w, http.StatusOK, "typesense", "", pg)
}

// newTypesenseCharts draws the fullest memory, the fullest disk and the
// searches of all servers.
func newTypesenseCharts(steps []typesenseStep, rg serverRange) (memory, disk, searches BarChart) {
	mem, dsk, rate := make([]linePoint, len(steps)), make([]linePoint, len(steps)), make([]linePoint, len(steps))
	point := func(at time.Time, checked bool, value int64, tip string) linePoint {
		switch {
		case !checked:
			return linePoint{At: at, Tip: "No checks"}
		case value < 0:
			return linePoint{At: at, Tip: "Not reported"}
		}
		return linePoint{At: at, Value: value, Row: value, Tip: tip, Any: true}
	}
	for i, s := range steps {
		note := ""
		if s.Checked < s.Known {
			note = fmt.Sprintf(" · %d of %d servers checked", s.Checked, s.Known)
		}
		mem[i] = point(s.At, s.Checked > 0, s.Memory, fmt.Sprintf("%d%% · %s", s.Memory, s.MemoryOf))
		dsk[i] = point(s.At, s.Checked > 0, s.Disk, fmt.Sprintf("%d%% · %s", s.Disk, s.DiskOf))
		rate[i] = point(s.At, s.Checked > 0, s.Searches, rateText(s.Searches)+" a second"+note)
		rate[i].Row = (rate[i].Row + 5) / 10
	}
	title := ", highest per " + rg.Per + ", last " + rg.Text
	memory, _ = newLineChart("Memory in use on the fullest Typesense server"+title, mem, Series{Name: "Memory (%)", Class: "series-1"}, rg.scale, 0, percentScale, axisPercent)
	disk, _ = newLineChart("Disk in use on the fullest Typesense server"+title, dsk, Series{Name: "Disk (%)", Class: "series-1"}, rg.scale, 0, percentScale, axisPercent)
	searches, _ = newLineChart("Searches a second on all Typesense servers"+title, rate, Series{Name: "Searches a second", Class: "series-1"}, rg.scale, 0, niceScale, rateText)
	return memory, disk, searches
}

// rateText formats a rate a second that is stored in tenths.
func rateText(tenth int64) string {
	if tenth < 1000 {
		return strings.TrimSuffix(fmt.Sprintf("%d.%d", tenth/10, tenth%10), ".0")
	}
	return compact((tenth + 5) / 10)
}

// figureText formats a figure of a Typesense server, or a dash for one that it
// didn't report (-1).
func figureText(kind string, n int64) string {
	if n < 0 {
		return "—"
	}
	switch kind {
	case "bytes":
		return humanBytes(n)
	case "percent":
		return axisPercent(n)
	case "rate":
		return rateText(n)
	case "micros":
		return microsText(n)
	}
	return compact(n)
}

// typesenseServerCharts are the charts of a server's page, with what stands
// above them. Peaks are -1 when nothing is known.
type typesenseServerCharts struct {
	Memory, Process, Disk, Searches, SearchTime, CPU, Writes, WriteTime, Queued BarChart

	MemoryDrawn, LimitDrawn, DiskDrawn                                 bool // the dashed lines
	PeakProcess, PeakSwap, PeakCPU, PeakSearches, PeakTime, PeakWrites int64
	PeakWriteTime, PeakQueued                                          int64
}

func newTypesenseServerCharts(points []store.TypesensePoint, state store.TypesenseState, memoryLimit int64, rg serverRange) typesenseServerCharts {
	out := typesenseServerCharts{PeakProcess: -1, PeakSwap: -1, PeakCPU: -1, PeakSearches: -1, PeakTime: -1, PeakWrites: -1, PeakWriteTime: -1, PeakQueued: -1}
	for _, p := range points {
		if p.Checks == 0 {
			continue
		}
		for _, f := range []struct {
			peak  *int64
			value int64
		}{{&out.PeakProcess, p.ProcessMemory}, {&out.PeakSwap, p.SwapUsed}, {&out.PeakCPU, p.CPUPercent}, {&out.PeakSearches, p.SearchRate}, {&out.PeakTime, p.SearchUs},
			{&out.PeakWrites, p.WriteRate}, {&out.PeakWriteTime, p.WriteUs}, {&out.PeakQueued, p.QueuedWrites}} {
			*f.peak = max(*f.peak, f.value)
		}
	}
	title := ", highest per " + rg.Per + ", last " + rg.Text
	// draw makes a chart of one figure. missing says why a step has none.
	draw := func(name, series string, limit int64, scale func(int64) (int64, int64), axis func(int64) string, missing string,
		value func(store.TypesensePoint) int64, row func(int64) int64, tip func(store.TypesensePoint) string) (BarChart, bool) {
		line := make([]linePoint, len(points))
		for i, p := range points {
			line[i] = linePoint{At: p.At, Tip: "No checks"}
			if p.Checks == 0 {
				continue
			}
			if v := value(p); v >= 0 {
				line[i] = linePoint{At: p.At, Value: v, Row: row(v), Tip: tip(p), Any: true}
			} else {
				line[i].Tip = missing
			}
		}
		return newLineChart(name+title, line, Series{Name: series, Class: "series-1"}, rg.scale, limit, scale, axis)
	}
	same := func(v int64) int64 { return v }
	tenth := func(v int64) int64 { return (v + 5) / 10 }
	of := func(used, total int64) string {
		if total <= 0 {
			return humanBytes(used)
		}
		return humanBytes(used) + " of " + humanBytes(total)
	}
	const none, idle = "Not reported", "No searches"
	out.Memory, out.MemoryDrawn = draw("Memory of the machine in use", "In use (MiB)", state.MemoryTotal, bytesScale, axisBytes, none,
		func(p store.TypesensePoint) int64 { return p.MemoryUsed }, mebibytes, func(p store.TypesensePoint) string { return of(p.MemoryUsed, p.MemoryTotal) })
	out.Process, out.LimitDrawn = draw("Memory of Typesense itself", "Typesense (MiB)", memoryLimit, bytesScale, axisBytes, none,
		func(p store.TypesensePoint) int64 { return p.ProcessMemory }, mebibytes, func(p store.TypesensePoint) string { return of(p.ProcessMemory, memoryLimit) })
	out.Disk, out.DiskDrawn = draw("Disk in use", "In use (MiB)", state.DiskTotal, bytesScale, axisBytes, none,
		func(p store.TypesensePoint) int64 { return p.DiskUsed }, mebibytes, func(p store.TypesensePoint) string { return of(p.DiskUsed, p.DiskTotal) })
	out.CPU, _ = draw("CPU of the machine", "CPU (%)", 0, percentScale, axisPercent, none,
		func(p store.TypesensePoint) int64 { return p.CPUPercent }, same, func(p store.TypesensePoint) string { return axisPercent(p.CPUPercent) })
	out.Searches, _ = draw("Searches a second", "Searches a second", 0, niceScale, rateText, none,
		func(p store.TypesensePoint) int64 { return p.SearchRate }, tenth, func(p store.TypesensePoint) string { return rateText(p.SearchRate) + " a second" })
	out.SearchTime, _ = draw("Average search time", "Time (µs)", 0, niceScale, microsText, idle,
		func(p store.TypesensePoint) int64 { return p.SearchUs }, same, func(p store.TypesensePoint) string { return microsText(p.SearchUs) })
	out.Writes, _ = draw("Writes a second", "Writes a second", 0, niceScale, rateText, none,
		func(p store.TypesensePoint) int64 { return p.WriteRate }, tenth, func(p store.TypesensePoint) string { return rateText(p.WriteRate) + " a second" })
	out.WriteTime, _ = draw("Average write time", "Time (µs)", 0, niceScale, microsText, "No writes",
		func(p store.TypesensePoint) int64 { return p.WriteUs }, same, func(p store.TypesensePoint) string { return microsText(p.WriteUs) })
	out.Queued, _ = draw("Batches of writes waiting", "Waiting", 0, niceScale, compact, none,
		func(p store.TypesensePoint) int64 { return p.QueuedWrites }, same, func(p store.TypesensePoint) string { return compact(p.QueuedWrites) + " waiting" })
	return out
}

// typesenseForm holds the values a form re-renders with after a failed save.
// The address and API key are deliberately absent: they are never echoed back
// to the browser.
type typesenseForm struct {
	Name         string
	Enabled      bool
	AlertEnabled bool
	MemoryLimit  string // MiB
	SlowSearch   string // ms
	Error        string
	Refusal      *tsmon.RightsError
}

func typesenseFormPage(form typesenseForm) map[string]any {
	return map[string]any{"Form": form, "Thresholds": tsmon.Thresholds, "Failures": tsmon.UnreachableAfter, "SlowAfter": tsmon.SlowAfter}
}

func (h *Handler) typesenseNew(w http.ResponseWriter, r *http.Request) {
	h.renderTypesenseNew(w, r, http.StatusOK, typesenseForm{Enabled: true, SlowSearch: "0"})
}

func (h *Handler) renderTypesenseNew(w http.ResponseWriter, r *http.Request, status int, form typesenseForm) {
	h.render(w, status, "typesense_new", "", h.newPage(r, "Add Typesense server", "typesense", typesenseFormPage(form)))
}

// typesenseEdit shows a server's settings and delete action.
func (h *Handler) typesenseEdit(w http.ResponseWriter, r *http.Request) {
	s, ok := h.typesenseOr404(w, r)
	if !ok {
		return
	}
	t := s.Target
	form := typesenseForm{Name: t.Name, Enabled: t.Enabled, AlertEnabled: t.AlertEnabled, SlowSearch: strconv.Itoa(t.SlowSearchMs)}
	if t.MemoryLimit > 0 {
		form.MemoryLimit = strconv.FormatInt(t.MemoryLimit>>20, 10)
	}
	h.renderTypesenseEdit(w, r, http.StatusOK, t, form)
}

func (h *Handler) renderTypesenseEdit(w http.ResponseWriter, r *http.Request, status int, t store.TypesenseTarget, form typesenseForm) {
	data := typesenseFormPage(form)
	data["Target"] = t
	h.render(w, status, "typesense_edit", "", h.newPage(r, "Edit "+t.Name, "typesense", data))
}

// typesenseLogin reads the address and key of a form. changed is false when
// both are blank, which keeps the saved ones. A new key can go to the saved
// address, but the saved key never goes to a new address: whoever chose that
// address would learn the key.
func (h *Handler) typesenseLogin(r *http.Request, old *store.TypesenseTarget) (login tsmon.Login, changed bool, err error) {
	address, key := strings.TrimSpace(r.PostFormValue("address")), strings.TrimSpace(r.PostFormValue("api_key"))
	if old != nil && address == "" {
		login, err = tsmon.OpenLogin(h.opts.EncryptionKey, old.Endpoint)
		if err != nil || key == "" {
			return login, false, err
		}
		address = login.URL
	}
	if old != nil && key == "" {
		return login, false, tsmon.Problem("Enter the API key again when you change the address.")
	}
	login, err = tsmon.NewLogin(address, key)
	return login, true, err
}

func (h *Handler) typesenseTestNew(w http.ResponseWriter, r *http.Request) {
	h.typesenseConnectionTest(w, r, nil)
}

func (h *Handler) typesenseTestExisting(w http.ResponseWriter, r *http.Request) {
	if s, ok := h.typesenseOr404(w, r); ok {
		h.typesenseConnectionTest(w, r, &s.Target)
	}
}

func (h *Handler) typesenseConnectionTest(w http.ResponseWriter, r *http.Request, target *store.TypesenseTarget) {
	if !h.typesenseParse(w, r) {
		return
	}
	data := map[string]any{"BackURL": typesensePath + "/new", "TargetName": strings.TrimSpace(r.PostFormValue("name"))}
	if target != nil {
		data["BackURL"] = typesensePath + "/" + strconv.FormatInt(target.ID, 10) + "/edit"
		data["TargetName"] = target.Name
	}
	login, changed, err := h.typesenseLogin(r, target)
	data["UsedSaved"] = err == nil && !changed
	var state store.TypesenseState
	if err == nil {
		state, err = tsmon.Verify(r.Context(), login)
	}
	if err != nil {
		data["Failure"] = err.Error()
		var refusal *tsmon.RightsError
		if errors.As(err, &refusal) {
			data["Refusal"] = refusal
		}
	} else {
		data["State"], data["Problem"] = state, typesenseProblems[state.Problem]
	}
	part := ""
	if isHTMX(r) {
		part = "result"
	}
	h.render(w, http.StatusOK, "typesense_test", part, h.newPage(r, "Typesense connection test", "typesense", data))
}

func (h *Handler) typesenseTargetPage(w http.ResponseWriter, r *http.Request) {
	s, ok := h.typesenseOr404(w, r)
	if !ok {
		return
	}
	ctx, id := r.Context(), s.Target.ID
	policy, err := h.retention(ctx)
	if err != nil {
		h.serverError(w, err)
		return
	}
	view := parseServerView(r, typesensePath, typesensePath+"/"+strconv.FormatInt(id, 10), typesenseColumns)
	data := map[string]any{"Form": view, "Target": s.Target, "Badge": typesenseStateOf(s), "RetentionDays": policy.IssueDays}
	if s.State != nil {
		samples, err := h.store.TypesenseSamples(ctx, id, typesenseSampleLimit)
		if err != nil {
			h.serverError(w, err)
			return
		}
		points, err := h.store.TypesenseTrend(ctx, view.Range.Window, id)
		if err != nil {
			h.serverError(w, err)
			return
		}
		data["State"], data["Samples"], data["Status"] = s.State, samples, s
		if s.State.Problem != "" && s.Target.LastError == "" && s.Target.Enabled {
			data["Problem"] = typesenseProblems[s.State.Problem]
		}
		if points != nil {
			data["Charts"] = newTypesenseServerCharts(points, *s.State, s.Target.MemoryLimit, view.Range)
		}
	}
	pg := h.newPage(r, s.Target.Name, "typesense", data)
	if r.URL.Query().Get("saved") == "1" {
		pg.Flash = "Typesense server saved."
	}
	h.render(w, http.StatusOK, "typesense_target", "", pg)
}

// typesenseOr404 loads the server in the path. It writes the error response
// itself and returns false.
func (h *Handler) typesenseOr404(w http.ResponseWriter, r *http.Request) (store.TypesenseStatus, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		h.notFound(w, r)
		return store.TypesenseStatus{}, false
	}
	s, err := h.store.TypesenseStatus(r.Context(), id)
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

func (h *Handler) typesenseParse(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		h.errorPage(w, r, http.StatusBadRequest, "The form could not be read.")
		return false
	}
	return true
}

func (h *Handler) typesenseCreate(w http.ResponseWriter, r *http.Request) {
	if h.typesenseParse(w, r) {
		h.typesenseSave(w, r, nil)
	}
}

func (h *Handler) typesenseUpdate(w http.ResponseWriter, r *http.Request) {
	if s, ok := h.typesenseOr404(w, r); ok && h.typesenseParse(w, r) {
		h.typesenseSave(w, r, &s.Target)
	}
}

// typesenseSave adds a server, or changes old. A new address or key is only
// stored once a check with it has succeeded, so a key that could do damage
// never is.
func (h *Handler) typesenseSave(w http.ResponseWriter, r *http.Request, old *store.TypesenseTarget) {
	form := typesenseForm{
		Name: strings.TrimSpace(r.PostFormValue("name")), Enabled: r.PostFormValue("enabled") == "1", AlertEnabled: r.PostFormValue("alert_enabled") == "1",
		MemoryLimit: strings.TrimSpace(r.PostFormValue("memory_limit")), SlowSearch: strings.TrimSpace(r.PostFormValue("slow_search")),
	}
	fail := func(status int, message string) {
		form.Error = message
		if old == nil {
			h.renderTypesenseNew(w, r, status, form)
			return
		}
		h.renderTypesenseEdit(w, r, status, *old, form)
	}
	target, message := form.target()
	if message != "" {
		fail(http.StatusUnprocessableEntity, message)
		return
	}
	if old != nil {
		target.ID = old.ID
	} else {
		statuses, err := h.store.TypesenseStatuses(r.Context())
		if err != nil {
			h.serverError(w, err)
			return
		}
		if len(statuses) >= tsmon.MaxServers {
			fail(http.StatusUnprocessableEntity, fmt.Sprintf("Faultbox monitors at most %d Typesense servers.", tsmon.MaxServers))
			return
		}
	}
	var (
		state   store.TypesenseState
		changed = old == nil || r.PostFormValue("address") != "" || r.PostFormValue("api_key") != ""
	)
	if changed {
		login, _, err := h.typesenseLogin(r, old)
		if err == nil {
			state, err = tsmon.Verify(r.Context(), login)
		}
		if err != nil {
			errors.As(err, &form.Refusal)
			fail(http.StatusUnprocessableEntity, err.Error()+" Nothing was saved.")
			return
		}
		if target.Endpoint, err = login.Seal(h.opts.EncryptionKey); err != nil {
			h.serverError(w, err)
			return
		}
	}
	id, err := h.store.SaveTypesenseTarget(r.Context(), target)
	switch {
	case errors.Is(err, store.ErrConflict):
		fail(http.StatusConflict, "A Typesense server with that name already exists.")
		return
	case errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
		return
	case err != nil:
		h.serverError(w, err)
		return
	}
	if changed && target.Enabled {
		// What was just read spares the wait for the first check.
		state.At = time.Now().UTC()
		if _, err := h.store.RecordTypesenseCheck(r.Context(), id, state); err != nil {
			h.logger.Error("store the first Typesense check", "target_id", id, "error", err)
		}
	}
	action := "typesense_updated"
	if old == nil {
		action = "typesense_created"
	}
	h.audit(r, action, target.Name, "")
	h.logger.Info("Typesense monitoring target saved", "target_id", id, "user_id", h.userID(r))
	http.Redirect(w, r, typesensePath+"/"+strconv.FormatInt(id, 10)+"?saved=1", http.StatusSeeOther)
}

// target reads the form, or says what is wrong with it.
func (f *typesenseForm) target() (store.TypesenseTarget, string) {
	t := store.TypesenseTarget{Enabled: f.Enabled, AlertEnabled: f.AlertEnabled}
	var err error
	if t.Name, err = store.NormalizeRedisName(f.Name); err != nil {
		return t, "Server name is required and must be at most 100 characters."
	}
	f.Name = t.Name
	if f.MemoryLimit != "" {
		n, err := strconv.ParseInt(f.MemoryLimit, 10, 64)
		if err != nil || n < 0 || n > typesenseMaxMemory {
			return t, "The memory limit must be a whole number of MiB, or blank."
		}
		t.MemoryLimit = n << 20
	}
	if t.SlowSearchMs, err = strconv.Atoi(f.SlowSearch); err != nil || t.SlowSearchMs < 0 || t.SlowSearchMs > typesenseMaxSlow {
		return t, "The limit for slow searches must be 0 to 60000 milliseconds."
	}
	return t, ""
}

func (h *Handler) typesenseDelete(w http.ResponseWriter, r *http.Request) {
	s, ok := h.typesenseOr404(w, r)
	if !ok {
		return
	}
	if err := h.store.DeleteTypesenseTarget(r.Context(), s.Target.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.notFound(w, r)
			return
		}
		h.serverError(w, err)
		return
	}
	h.logger.Info("Typesense monitoring target deleted", "target_id", s.Target.ID, "user_id", h.userID(r))
	h.audit(r, "typesense_deleted", s.Target.Name, "")
	http.Redirect(w, r, typesensePath+"?done=deleted", http.StatusSeeOther)
}
