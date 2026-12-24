package dashboard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/grouping"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// issueForm is the list's filter state, as submitted in the query string.
type issueForm struct {
	Project  string
	Status   string
	Category string
	Env      string
	Release  string
	Type     string
	Q        string
	Range    string
	Sort     string
	Assigned string
	Page     int

	scope Scope // the switcher's choice: the default project and environment
}

var rangeDurations = map[string]time.Duration{
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
	"90d": 90 * 24 * time.Hour,
}

func parseIssueForm(r *http.Request) issueForm {
	q := r.URL.Query()
	f := issueForm{
		Status:   q.Get("status"),
		Category: q.Get("category"),
		Release:  strings.TrimSpace(q.Get("release")),
		Type:     strings.TrimSpace(q.Get("type")),
		Q:        strings.TrimSpace(q.Get("q")),
		Range:    q.Get("range"),
		Sort:     q.Get("sort"),
		Assigned: q.Get("assigned"),
	}
	// Project and environment come only from the switcher in the sidebar.
	f.scope = scopeFrom(r)
	f.Project, f.Env = f.scope.Project(), f.scope.Env
	if f.Assigned != "mine" && f.Assigned != "unassigned" {
		f.Assigned = ""
	}
	if !q.Has("status") {
		f.Status = store.IssueUnresolved
	}
	switch f.Status {
	case store.IssueUnresolved, store.IssueResolved, store.IssueIgnored, "all":
	default:
		f.Status = store.IssueUnresolved
	}
	switch f.Category {
	case store.CategoryQueue, store.CategoryNotification, store.CategoryAll:
	default:
		f.Category = store.CategoryErrors
	}
	if _, ok := rangeDurations[f.Range]; !ok {
		f.Range = ""
	}
	switch f.Sort {
	case store.SortCount, store.SortFirstSeen:
	default:
		f.Sort = store.SortLastSeen
	}
	f.Page, _ = strconv.Atoi(q.Get("page"))
	if f.Page < 1 {
		f.Page = 1
	}
	return f
}

func (f issueForm) filter(now time.Time) store.IssueFilter {
	sf := store.IssueFilter{
		Category: f.Category, Environment: f.Env, Release: f.Release, ExceptionType: f.Type,
		Search: f.Q, Sort: f.Sort, Page: f.Page, PerPage: 25,
	}
	switch f.Assigned {
	case "mine":
		// The current user ID is added by issueList after parsing the URL.
		sf.AssigneeID = -1
	case "unassigned":
		sf.Unassigned = true
	}
	sf.ProjectID, _ = strconv.ParseInt(f.Project, 10, 64)
	if f.Status != "all" {
		sf.Status = f.Status
	}
	if d, ok := rangeDurations[f.Range]; ok {
		sf.SeenFrom = now.Add(-d)
	}
	return sf
}

// values encodes the form, leaving out defaults so URLs stay short.
func (f issueForm) values() url.Values {
	v := url.Values{}
	set := func(k, val, def string) {
		if val != "" && val != def {
			v.Set(k, val)
		}
	}
	// Project and environment are the switcher's scope, not URL state.
	if f.Status != store.IssueUnresolved {
		v.Set("status", f.Status)
	}
	set("category", f.Category, store.CategoryErrors)
	set("release", f.Release, "")
	set("type", f.Type, "")
	set("q", f.Q, "")
	set("range", f.Range, "")
	set("sort", f.Sort, store.SortLastSeen)
	set("assigned", f.Assigned, "")
	if f.Page > 1 {
		v.Set("page", strconv.Itoa(f.Page))
	}
	return v
}

func (f issueForm) url() string {
	if enc := f.values().Encode(); enc != "" {
		return "/issues?" + enc
	}
	return "/issues"
}

// ListURL is the current list, filters and page included.
func (f issueForm) ListURL() string { return f.url() }

// PageURL links to another page of the same results.
func (f issueForm) PageURL(page int) string { f.Page = page; return f.url() }

// SortURL re-sorts the same results from page 1.
func (f issueForm) SortURL(sort string) string { f.Sort, f.Page = sort, 1; return f.url() }
func (f issueForm) StatusURL(status string) string {
	f.Status, f.Assigned, f.Page = status, "", 1
	return f.url()
}
func (f issueForm) CategoryURL(category string) string {
	f.Category, f.Page = category, 1
	return f.url()
}
func (f issueForm) AssignedURL(assigned string) string {
	f.Status, f.Assigned, f.Page = store.IssueUnresolved, assigned, 1
	return f.url()
}

// statusOption is one entry in the issue list's status menu.
type statusOption struct {
	Label   string
	URL     string
	Current bool
	Divider bool // starts a new group in the menu
}

var statusLabels = map[string]string{
	store.IssueUnresolved: "Open",
	store.IssueResolved:   "Resolved",
	store.IssueIgnored:    "Ignored",
	"all":                 "All statuses",
}

// StatusLabel names the list's status and assignee view for the menu button.
func (f issueForm) StatusLabel() string {
	var who string
	switch f.Assigned {
	case "mine":
		who = "Mine"
	case "unassigned":
		who = "Unassigned"
	}
	switch {
	case who == "":
		return statusLabels[f.Status]
	case f.Status == store.IssueUnresolved:
		return who
	default:
		return who + " · " + statusLabels[f.Status]
	}
}

// StatusOptions lists the status menu: open work first, then by status.
func (f issueForm) StatusOptions() []statusOption {
	status := func(s string) bool { return f.Assigned == "" && f.Status == s }
	return []statusOption{
		{Label: "Open", URL: f.StatusURL(store.IssueUnresolved), Current: status(store.IssueUnresolved)},
		{Label: "Unassigned", URL: f.AssignedURL("unassigned"), Current: f.Assigned == "unassigned"},
		{Label: "Mine", URL: f.AssignedURL("mine"), Current: f.Assigned == "mine"},
		{Label: "Resolved", URL: f.StatusURL(store.IssueResolved), Current: status(store.IssueResolved), Divider: true},
		{Label: "Ignored", URL: f.StatusURL(store.IssueIgnored), Current: status(store.IssueIgnored)},
		{Label: "All statuses", URL: f.StatusURL("all"), Current: status("all")},
	}
}

// sortOption is one entry in the issue list's sort menu.
type sortOption struct {
	Label   string
	Hint    string
	URL     string
	Current bool
}

// SortOptions lists the sort menu.
func (f issueForm) SortOptions() []sortOption {
	option := func(sort, label, hint string) sortOption {
		return sortOption{Label: label, Hint: hint, URL: f.SortURL(sort), Current: f.Sort == sort}
	}
	return []sortOption{
		option(store.SortLastSeen, "Most recent", "Last seen first"),
		option(store.SortCount, "Most frequent", "Highest count first"),
		option(store.SortFirstSeen, "Newest", "First seen most recently"),
	}
}

// SortLabel names the current sort for the menu button.
func (f issueForm) SortLabel() string {
	for _, o := range f.SortOptions() {
		if o.Current {
			return o.Label
		}
	}
	return ""
}

// filterChip is one applied filter, shown with a link that removes it.
type filterChip struct {
	Label     string
	Value     string
	RemoveURL string
}

var rangeLabels = map[string]string{"24h": "24 hours", "7d": "7 days", "30d": "30 days", "90d": "90 days"}

// ActiveFilters lists the filters from the Filters menu that are applied.
// Search, status and category have their own controls, and project and
// environment belong to the switcher, so they stay out.
func (f issueForm) ActiveFilters() []filterChip {
	f.Page = 1
	var chips []filterChip
	if f.Release != "" {
		g := f
		g.Release = ""
		chips = append(chips, filterChip{"Release", f.Release, g.url()})
	}
	if f.Type != "" {
		g := f
		g.Type = ""
		short := f.Type
		if i := strings.LastIndex(short, `\`); i >= 0 {
			short = short[i+1:]
		}
		chips = append(chips, filterChip{"Type", short, g.url()})
	}
	if f.Range != "" {
		g := f
		g.Range = ""
		chips = append(chips, filterChip{"Seen in", rangeLabels[f.Range], g.url()})
	}
	return chips
}

// FilterCount is how many filters from the Filters menu are applied.
func (f issueForm) FilterCount() int { return len(f.ActiveFilters()) }

// ClearFiltersURL drops the Filters menu's filters, keeping search, status,
// category and sort.
func (f issueForm) ClearFiltersURL() string {
	f.Release, f.Type, f.Range, f.Page = "", "", "", 1
	return f.url()
}

// Filtered reports whether anything beyond the defaults is applied.
func (f issueForm) Filtered() bool {
	return f.Release != "" || f.Type != "" || f.Q != "" || f.Range != "" ||
		f.Status != store.IssueUnresolved || f.Category != store.CategoryErrors || f.Assigned != ""
}

type issueRow struct {
	store.IssueSummary
	ProjectName string
	Spark       string
	Bars        []SparkBar
}

func (h *Handler) projectNames(r *http.Request) (map[int64]string, []store.Project, error) {
	projects, err := h.store.Projects(r.Context())
	if err != nil {
		return nil, nil, err
	}
	names := make(map[int64]string, len(projects))
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	return names, projects, nil
}

func (h *Handler) issueRows(names map[int64]string, issues []store.IssueSummary) []issueRow {
	rows := make([]issueRow, len(issues))
	for i, is := range issues {
		rows[i] = issueRow{IssueSummary: is, ProjectName: names[is.ProjectID], Spark: sparkline(is.Trend), Bars: sparkBars(is.Trend)}
	}
	return rows
}

func (h *Handler) issueList(w http.ResponseWriter, r *http.Request) {
	form := parseIssueForm(r)
	f := form.filter(time.Now())
	if f.AssigneeID == -1 {
		f.AssigneeID = h.userID(r)
	}
	page, err := h.store.ListIssues(r.Context(), f)
	if err != nil {
		h.serverError(w, err)
		return
	}
	counts, err := h.store.CountIssues(r.Context(), f)
	if err != nil {
		h.serverError(w, err)
		return
	}
	names, projects, err := h.projectNames(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	facets, err := h.store.IssueFacets(r.Context(), f.ProjectID)
	if err != nil {
		h.serverError(w, err)
		return
	}

	data := map[string]any{
		"Form":          form,
		"Rows":          h.issueRows(names, page.Issues),
		"Page":          page,
		"Counts":        counts,
		"Total":         counts.For(form.Category),
		"ShowProject":   f.ProjectID == 0 && len(projects) > 1,
		"Projects":      projects,
		"Facets":        facets,
		"First":         (page.Page-1)*page.PerPage + 1,
		"Last":          (page.Page-1)*page.PerPage + len(page.Issues),
		"CurrentUserID": h.userID(r),
	}
	// Filter changes swap only the results; the browser URL follows (hx-push-url).
	// The partial also refreshes the tabs, status and sort menus and filter count
	// out of band, so their links keep the new search and filters.
	partial := isHTMX(r) && r.Header.Get("HX-Target") == "issue-results"
	data["Partial"] = partial
	pg := h.newPage(r, "Issues", "issues", data)
	if partial {
		h.render(w, http.StatusOK, "issues", "issue_results", pg)
		return
	}
	h.render(w, http.StatusOK, "issues", "", pg)
}

// ---- detail ----

type frameView struct {
	Function string
	Location string
	InApp    bool
}

type frameGroup struct {
	InApp     bool
	Collapsed bool
	Frames    []frameView
}

type traceView struct {
	Groups  []frameGroup
	Omitted int
	Empty   bool
}

// isAppFrame reports whether a frame is highlighted as the app's own code.
// The entry script (public/index.php or artisan) is in nearly every trace and
// says nothing about the error, so it folds away with the framework. This only
// affects display: grouping keeps its own rule.
func isAppFrame(f grouping.Frame) bool {
	switch file := grouping.NormalizePath(f.File); {
	case file == "artisan", file == "index.php", strings.HasSuffix(file, "public/index.php"):
		return false
	}
	return grouping.IsInApp(f)
}

func buildTrace(raw string) traceView {
	var st struct {
		Frames        []grouping.Frame `json:"frames"`
		FramesOmitted int              `json:"frames_omitted"`
	}
	_ = json.Unmarshal([]byte(raw), &st)
	tv := traceView{Omitted: st.FramesOmitted, Empty: len(st.Frames) == 0}

	anyInApp := false
	for _, f := range st.Frames {
		if isAppFrame(f) {
			anyInApp = true
			break
		}
	}
	for _, f := range st.Frames {
		inApp := isAppFrame(f)
		fv := frameView{InApp: inApp}
		switch {
		case f.Class != "" && f.Function != "":
			fv.Function = f.Class + "::" + f.Function
		case f.Function != "":
			fv.Function = f.Function
		}
		if f.File != "" {
			fv.Location = grouping.NormalizePath(f.File)
			if f.Line > 0 {
				fv.Location += ":" + strconv.Itoa(f.Line)
			}
		}
		n := len(tv.Groups)
		if n == 0 || tv.Groups[n-1].InApp != inApp {
			// Dependency frames fold away unless they are all there is.
			tv.Groups = append(tv.Groups, frameGroup{InApp: inApp, Collapsed: !inApp && anyInApp})
			n++
		}
		tv.Groups[n-1].Frames = append(tv.Groups[n-1].Frames, fv)
	}
	return tv
}

type requestView struct {
	URL     string
	Method  string
	Route   string
	Status  int
	Headers [][2]string
}

func buildRequest(raw string) *requestView {
	if raw == "" {
		return nil
	}
	var rq struct {
		URL        string            `json:"url"`
		Method     string            `json:"method"`
		StatusCode int               `json:"status_code"`
		Route      string            `json:"route"`
		Headers    map[string]string `json:"headers"`
	}
	if json.Unmarshal([]byte(raw), &rq) != nil {
		return nil
	}
	v := &requestView{URL: rq.URL, Method: rq.Method, Route: rq.Route, Status: rq.StatusCode}
	for k, val := range rq.Headers {
		v.Headers = append(v.Headers, [2]string{k, val})
	}
	sort.Slice(v.Headers, func(i, j int) bool { return v.Headers[i][0] < v.Headers[j][0] })
	return v
}

// prettyJSON indents a JSON blob for display; empty or null gives "".
func prettyJSON(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "{}" {
		return ""
	}
	var buf bytes.Buffer
	if json.Indent(&buf, []byte(raw), "", "  ") != nil {
		return raw
	}
	return buf.String()
}

// dataField is one name and value of an event's extra data. Block values
// span several lines.
type dataField struct {
	Name  string
	Value string
	Block bool
}

// dataFields lists the values of a stored JSON object in their original
// order. Nested objects become dotted names (cart.id), lists stay as JSON.
// Empty or null data gives nil.
func dataFields(raw string) []dataField {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "{}" || raw == "[]" {
		return nil
	}
	if !json.Valid([]byte(raw)) {
		return []dataField{{Name: "value", Value: raw, Block: true}}
	}
	return appendFields(nil, "", []byte(raw), 0)
}

func appendFields(out []dataField, name string, raw []byte, depth int) []dataField {
	raw = bytes.TrimSpace(raw)
	if depth < 4 && len(raw) > 0 && raw[0] == '{' {
		dec := json.NewDecoder(bytes.NewReader(raw))
		if _, err := dec.Token(); err == nil && dec.More() {
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return out
				}
				field, _ := key.(string) // object keys are always strings
				var val json.RawMessage
				if err := dec.Decode(&val); err != nil {
					return out
				}
				out = appendFields(out, strings.TrimPrefix(name+"."+field, "."), val, depth+1)
			}
			return out
		}
	}
	f := dataField{Name: cmp.Or(name, "value"), Value: string(raw)}
	var text string
	switch {
	case json.Unmarshal(raw, &text) == nil && raw[0] == '"':
		f.Value, f.Block = text, strings.Contains(text, "\n")
	case len(raw) > 60 && (raw[0] == '[' || raw[0] == '{'):
		f.Value, f.Block = prettyJSON(string(raw)), true
	}
	return append(out, f)
}

func (h *Handler) loadIssue(w http.ResponseWriter, r *http.Request) (store.Issue, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		h.notFound(w, r)
		return store.Issue{}, false
	}
	is, err := h.store.Issue(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return store.Issue{}, false
	}
	if err != nil {
		h.serverError(w, err)
		return store.Issue{}, false
	}
	return is, true
}

func (h *Handler) issueShow(w http.ResponseWriter, r *http.Request) {
	is, ok := h.loadIssue(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	project, err := h.store.Project(ctx, is.ProjectID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	envs, err := h.store.IssueBreakdown(ctx, is.ID, "environment")
	if err != nil {
		h.serverError(w, err)
		return
	}
	releases, err := h.store.IssueBreakdown(ctx, is.ID, "release")
	if err != nil {
		h.serverError(w, err)
		return
	}
	trend, err := h.store.IssueTrend(ctx, is.ID, 30)
	if err != nil {
		h.serverError(w, err)
		return
	}
	var month, week int64
	for i, d := range trend {
		n := d.Errors + d.QueueFailures
		month += n
		if i >= len(trend)-7 {
			week += n
		}
	}
	eventsOffset, _ := strconv.Atoi(r.URL.Query().Get("events"))
	eventsOffset = max(0, min(eventsOffset, 10_000))
	events, moreEvents, err := h.store.IssueEventList(ctx, is.ID, 20, eventsOffset)
	if err != nil {
		h.serverError(w, err)
		return
	}

	view, err := h.issueEventView(ctx, is, r.URL.Query().Get("event"))
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}

	h.render(w, http.StatusOK, "issue", "", h.newPage(r, is.ExceptionType, "issues", map[string]any{
		"Issue":         is,
		"Project":       project,
		"Envs":          envs,
		"Releases":      releases,
		"Chart":         newSideChart("Events per day, last 30 days", trend, []string{"Events"}),
		"Month":         month,
		"Week":          week,
		"Events":        events,
		"MoreEvents":    moreEvents,
		"EventsNext":    eventsOffset + 20,
		"EventsPrev":    max(0, eventsOffset-20),
		"EventsAt":      eventsOffset,
		"View":          view,
		"CurrentUserID": h.userID(r),
	}))
}

// eventView is the event shown on an issue's page.
type eventView struct {
	Event *store.EventDetail // nil when only the stored sample is left
	// Newer and Older are the neighbouring events' UUIDs, or "".
	Newer, Older string
	// Differs is set when the event has another exception or message than
	// the issue's heading, so the page shows both.
	Differs  bool
	Trace    traceView
	Request  *requestView
	Job      []dataField
	JobURL   string
	User     []dataField
	Context  []dataField
	IsSample bool
	// Notification is set for failed Laravel notifications, which have
	// no stack trace or request.
	Notification *notificationView
}

// issueEventView loads the event with the given UUID, or the latest one when
// uuid is empty. After retention removes every event, the issue's stored
// sample still shows a trace (D13).
func (h *Handler) issueEventView(ctx context.Context, is store.Issue, uuid string) (eventView, error) {
	var v eventView
	ev, err := h.store.IssueEventDetail(ctx, is.ID, uuid)
	if errors.Is(err, store.ErrNotFound) && uuid == "" {
		var sample map[string]json.RawMessage
		_ = json.Unmarshal([]byte(is.SampleContext), &sample)
		v.IsSample = true
		v.Trace = buildTrace(is.SampleStacktrace)
		v.Request = buildRequest(string(sample["request"]))
		v.Job = dataFields(string(sample["job"]))
		v.User = dataFields(string(sample["user"]))
		if is.Category == store.CategoryNotification {
			v.Notification = parseNotificationView(string(sample["notification"]))
		} else {
			v.Context = dataFields(string(sample["context"]))
		}
		return v, nil
	}
	if err != nil {
		return v, err
	}

	v.Event = &ev
	v.Differs = ev.ExceptionType != is.ExceptionType || ev.Message != is.Message
	v.Trace = buildTrace(ev.Stacktrace)
	v.Request = buildRequest(ev.RequestContext)
	v.User = dataFields(ev.UserContext)
	if is.Category == store.CategoryNotification {
		v.Notification = parseNotificationView(ev.EventContext)
	} else {
		v.Context = dataFields(ev.EventContext)
	}
	if v.Newer, v.Older, err = h.store.IssueEventNeighbors(ctx, is.ID, ev); err != nil {
		return v, err
	}
	if is.Category == store.CategoryQueue {
		job, err := h.store.FailedJob(ctx, ev.ID)
		switch {
		case err == nil:
			v.Job = jobFields(job)
			v.JobURL = "/queue-failures/" + strconv.FormatInt(ev.ID, 10)
		case !errors.Is(err, store.ErrNotFound):
			return v, err
		}
	}
	return v, nil
}

// jobFields lists what is known about the job behind a failed-job event.
func jobFields(job store.FailedJobDetail) []dataField {
	outcome := map[string]string{
		"terminal": "terminal (out of retries)",
		"attempt":  "retry (the job runs again)",
		"manual":   "manual (the job called $this->fail())",
	}[job.Kind]
	attempts := ""
	if job.Attempts > 0 {
		attempts = strconv.Itoa(job.Attempts)
		if job.MaxTries > 0 {
			attempts += " of " + strconv.Itoa(job.MaxTries)
		}
	}
	var out []dataField
	for _, f := range []dataField{
		{Name: "id", Value: job.JobID},
		{Name: "outcome", Value: cmp.Or(outcome, job.Kind)},
		{Name: "attempts", Value: attempts},
		{Name: "queue", Value: job.Queue},
		{Name: "connection", Value: job.Connection},
		{Name: "batch", Value: job.BatchID},
	} {
		if f.Value != "" {
			out = append(out, f)
		}
	}
	for _, f := range dataFields(job.Payload) {
		f.Name = "payload." + f.Name
		out = append(out, f)
	}
	return out
}

func (h *Handler) issueSetStatus(w http.ResponseWriter, r *http.Request) {
	is, ok := h.loadIssue(w, r)
	if !ok {
		return
	}
	status := r.PostFormValue("status")
	if status != store.IssueResolved && status != store.IssueIgnored && status != store.IssueUnresolved {
		h.errorPage(w, r, http.StatusBadRequest, "Unknown issue status.")
		return
	}
	if err := h.store.SetIssueStatus(r.Context(), is.ID, status); err != nil {
		h.serverError(w, err)
		return
	}
	h.logger.Info("issue status changed", "issue_id", is.ID, "status", status, "user_id", h.userID(r))
	if !isHTMX(r) {
		// statusReturnPath only returns local issue or failed-job paths.
		http.Redirect(w, r, statusReturnPath(r.PostFormValue("next"), is.ID), http.StatusSeeOther) //nolint:gosec // G710: local paths only, see statusReturnPath
		return
	}
	is, err := h.store.Issue(r.Context(), is.ID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "issue", "issue_status", h.newPage(r, is.ExceptionType, "issues", map[string]any{"Issue": is}))
}

func (h *Handler) issueAssign(w http.ResponseWriter, r *http.Request) {
	is, ok := h.loadIssue(w, r)
	if !ok {
		return
	}
	userID := h.userID(r)
	if r.PostFormValue("assigned") != "me" {
		userID = 0
	}
	if err := h.store.AssignIssue(r.Context(), is.ID, userID); err != nil {
		h.serverError(w, err)
		return
	}
	h.logger.Info("issue assignment changed", "issue_id", is.ID, "assigned_user_id", userID, "user_id", h.userID(r))
	next := issueListReturnPath(r.PostFormValue("next"))
	if detail := "/issues/" + strconv.FormatInt(is.ID, 10); r.PostFormValue("next") == detail {
		next = detail
	}
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // G710: this issue's page or a local /issues URL
}

func (h *Handler) issueBulk(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.errorPage(w, r, http.StatusBadRequest, "Invalid issue selection.")
		return
	}
	ids := make([]int64, 0, min(len(r.Form["id"]), 100))
	seen := make(map[int64]struct{}, 100)
	for _, raw := range r.Form["id"] {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			h.errorPage(w, r, http.StatusBadRequest, "Select valid issues.")
			return
		}
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
			seen[id] = struct{}{}
		}
		if len(ids) > 100 {
			h.errorPage(w, r, http.StatusBadRequest, "Select no more than 100 issues.")
			return
		}
	}
	operation := r.PostFormValue("operation")
	var updateErr error
	switch operation {
	case store.IssueResolved, store.IssueIgnored, store.IssueUnresolved:
		updateErr = h.store.SetIssueStatuses(r.Context(), ids, operation)
	case "assign_me":
		updateErr = h.store.AssignIssues(r.Context(), ids, h.userID(r))
	case "unassign":
		updateErr = h.store.AssignIssues(r.Context(), ids, 0)
	default:
		updateErr = errors.New("unknown bulk operation")
	}
	if updateErr != nil {
		h.errorPage(w, r, http.StatusBadRequest, "Choose issues and a valid bulk action.")
		return
	}
	h.logger.Info("bulk issue update", "issue_count", len(ids), "operation", operation, "user_id", h.userID(r))
	http.Redirect(w, r, issueListReturnPath(r.PostFormValue("next")), http.StatusSeeOther) //nolint:gosec // G710: issueListReturnPath only returns a local /issues URL
}

func issueListReturnPath(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Path != "/issues" {
		return "/issues"
	}
	return (&url.URL{Path: "/issues", RawQuery: u.Query().Encode()}).String()
}

// statusReturnPath is where a plain (non-HTMX) status form returns to: the
// failed-job page or issue list it was sent from, or the issue. Only these
// local paths are accepted, so the field can't redirect off-site.
func statusReturnPath(next string, issueID int64) string {
	if rest, ok := strings.CutPrefix(next, "/queue-failures/"); ok && rest != "" {
		if _, err := strconv.ParseInt(rest, 10, 64); err == nil {
			return next
		}
	}
	if u, err := url.Parse(next); err == nil && u.Scheme == "" && u.Host == "" && u.User == nil && u.Path == "/issues" {
		return (&url.URL{Path: "/issues", RawQuery: u.Query().Encode()}).String()
	}
	return "/issues/" + strconv.FormatInt(issueID, 10)
}

// notificationView is what a failed Laravel notification event says about
// the notification.
type notificationView struct {
	Notification string `json:"notification"`
	Channel      string `json:"channel"`
	Notifiable   string `json:"notifiable"`
}

func parseNotificationView(raw string) *notificationView {
	var v notificationView
	if raw == "" || json.Unmarshal([]byte(raw), &v) != nil || v.Notification == "" {
		return nil
	}
	return &v
}
