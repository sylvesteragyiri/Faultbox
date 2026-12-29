// Package dashboard serves the server-rendered web UI (Go templates + HTMX).
package dashboard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/httpx"
	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/web"
)

// Options configures the dashboard.
type Options struct {
	Store      *store.Store
	Logger     *slog.Logger
	CSRFKey    []byte
	SessionTTL time.Duration
	TrustProxy bool
	// DeviceKey signs known-device cookies (auth.Keys.Device).
	DeviceKey []byte
	// BcryptCost is the cost user passwords are hashed with.
	BcryptCost int
	// ClientIPHeader is config.Config.ClientIPHeader.
	ClientIPHeader string
	Version        string
	// RetentionDays and ShortRetentionHours are the environment's retention
	// values; the Settings page can override them (store.Retention).
	RetentionDays       int
	ShortRetentionHours int
	// PublicURL is the address Laravel apps report to, shown in setup snippets.
	PublicURL string
	// Turnstile protects dashboard login when both keys are configured.
	TurnstileSiteKey   string
	TurnstileSecretKey string
	// TurnstileHTTPClient can be set in tests; production defaults to a short timeout.
	TurnstileHTTPClient *http.Client
	// Metrics reports ingestion counters for the Settings page.
	Metrics func() ingest.Snapshot
	// EncryptionKey seals channel secrets (D17).
	EncryptionKey []byte
	// Notifier sends test alerts and retries deliveries (M6).
	Notifier Notifier
}

// Notifier is what the dashboard needs from the notification service.
type Notifier interface {
	SendTest(ctx context.Context, channelID int64) (int64, error)
	Retry(ctx context.Context, id int64) error
	InvalidateChannels()
}

// Handler is the dashboard's root handler.
type Handler struct {
	opts            Options
	store           *store.Store
	logger          *slog.Logger
	pages           map[string]*template.Template
	tables          tableSizes // for the Settings page
	handler         http.Handler
	loginByIP       *auth.FailureLimiter
	loginByID       *auth.FailureLimiter
	turnstileClient *http.Client
	dummyHash       string // checked when a login names an unknown user
}

// Login limits: 10 failures per IP and 5 per email in 15 minutes (D9). A
// browser that has logged in as the email before has its own 5.
const (
	loginFailuresPerIP    = 10
	loginFailuresPerEmail = 5
	loginFailureWindow    = 15 * time.Minute
)

// New builds the dashboard handler.
func New(opts Options) (*Handler, error) {
	h := &Handler{
		opts:            opts,
		store:           opts.Store,
		logger:          opts.Logger,
		loginByIP:       auth.NewFailureLimiter(loginFailuresPerIP, loginFailureWindow),
		loginByID:       auth.NewFailureLimiter(loginFailuresPerEmail, loginFailureWindow),
		turnstileClient: opts.TurnstileHTTPClient,
	}
	if h.turnstileClient == nil {
		h.turnstileClient = &http.Client{Timeout: 5 * time.Second}
	}
	var err error
	if h.dummyHash, err = auth.NewDummyHash(opts.BcryptCost); err != nil {
		return nil, err
	}
	if err := h.parseTemplates(); err != nil {
		return nil, err
	}

	static, err := fs.Sub(web.FS, "static")
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheStatic(http.FileServerFS(static))))

	mux.HandleFunc("GET /login", h.loginPage)
	mux.HandleFunc("POST /login", h.login)

	mux.HandleFunc("GET /login/code", h.loginCodePage)
	mux.HandleFunc("POST /login/code", h.loginCode)

	authed := http.NewServeMux()
	// admin registers a route only admins may use. Everything that changes
	// how Faultbox works, or shows how it is set up, goes through it.
	admin := func(pattern string, handler http.HandlerFunc) {
		authed.HandleFunc(pattern, h.requireAdmin(handler))
	}
	authed.HandleFunc("GET /account", h.accountPage)
	authed.HandleFunc("POST /account/password", h.accountPassword)
	authed.HandleFunc("POST /account/logout-everywhere", h.accountLogoutEverywhere)
	authed.HandleFunc("POST /account/mfa/setup", h.mfaSetup)
	authed.HandleFunc("POST /account/mfa/enable", h.mfaEnable)
	authed.HandleFunc("POST /account/mfa/codes", h.mfaNewCodes)
	authed.HandleFunc("POST /account/mfa/disable", h.mfaDisable)
	admin("GET /users", h.usersPage)
	admin("POST /users/{id}/role", h.userSetRole)
	admin("POST /users/{id}/logout-everywhere", h.userLogoutEverywhere)
	admin("GET /audit", h.auditPage)
	authed.HandleFunc("POST /logout", h.logout)
	authed.HandleFunc("POST /scope", h.setScope)
	authed.HandleFunc("GET /{$}", h.overview)
	authed.HandleFunc("GET /projects", h.projectList)
	admin("GET /projects/new", h.projectNew)
	admin("POST /projects", h.projectCreate)
	admin("GET /projects/{id}", h.projectShow)
	admin("POST /projects/{id}", h.projectUpdate)
	admin("POST /projects/{id}/status", h.projectSetStatus)
	admin("POST /projects/{id}/key", h.projectRotateKey)
	authed.HandleFunc("GET /issues", h.issueList)
	authed.HandleFunc("GET /issues/{id}", h.issueShow)
	authed.HandleFunc("POST /issues/{id}/status", h.issueSetStatus)
	authed.HandleFunc("POST /issues/{id}/assign", h.issueAssign)
	authed.HandleFunc("POST /issues/bulk", h.issueBulk)
	authed.HandleFunc("GET /queue-failures", h.queueDashboard)
	authed.HandleFunc("GET /queue-failures/jobs", h.failedJobList)
	authed.HandleFunc("GET /queue-failures/{id}", h.failedJobShow)
	authed.HandleFunc("GET /requests", h.requestsPage)
	authed.HandleFunc("GET /requests/route", h.requestRoute)
	authed.HandleFunc("GET /requests/examples/{id}", h.requestExample)
	authed.HandleFunc("GET /queries", h.queriesPage)
	authed.HandleFunc("GET /queries/{id}", h.queryPage)
	authed.HandleFunc("GET /jobs", h.jobsPage)
	authed.HandleFunc("GET /jobs/runs/{id}", h.jobRunPage)
	authed.HandleFunc("GET /schedule", h.schedulePage)
	authed.HandleFunc("GET /app-notifications", h.appNotifications)
	authed.HandleFunc("GET /mail", h.mail)
	authed.HandleFunc("GET /commands", h.commands)
	authed.HandleFunc("GET /cache", h.cache)
	authed.HandleFunc("GET /outgoing", h.outgoingPage)
	authed.HandleFunc("GET /outgoing/{host}", h.outgoingHost)
	authed.HandleFunc("GET /octane", h.octanePage)
	authed.HandleFunc("GET /redis", h.redisPage)
	admin("GET /redis/new", h.redisNew)
	admin("POST /redis", h.redisSave)
	authed.HandleFunc("GET /redis/{id}", h.redisTargetPage)
	admin("GET /redis/{id}/edit", h.redisEdit)
	admin("POST /redis/test", h.redisTestNew)
	admin("POST /redis/{id}", h.redisSave)
	admin("POST /redis/{id}/test", h.redisTestExisting)
	admin("POST /redis/{id}/delete", h.redisDelete)
	authed.HandleFunc("GET /postgres", h.postgresPage)
	admin("GET /postgres/new", h.postgresNew)
	admin("POST /postgres", h.postgresCreate)
	authed.HandleFunc("GET /postgres/{id}", h.postgresTargetPage)
	admin("GET /postgres/{id}/edit", h.postgresEdit)
	admin("POST /postgres/test", h.postgresTestNew)
	admin("POST /postgres/{id}", h.postgresUpdate)
	admin("POST /postgres/{id}/test", h.postgresTestExisting)
	admin("POST /postgres/{id}/delete", h.postgresDelete)
	authed.HandleFunc("GET /typesense", h.typesensePage)
	admin("GET /typesense/new", h.typesenseNew)
	admin("POST /typesense", h.typesenseCreate)
	authed.HandleFunc("GET /typesense/{id}", h.typesenseTargetPage)
	admin("GET /typesense/{id}/edit", h.typesenseEdit)
	admin("POST /typesense/test", h.typesenseTestNew)
	admin("POST /typesense/{id}", h.typesenseUpdate)
	admin("POST /typesense/{id}/test", h.typesenseTestExisting)
	admin("POST /typesense/{id}/delete", h.typesenseDelete)
	admin("GET /notifications", h.notificationsPage)
	admin("GET /notifications/channels/new", h.channelNew)
	admin("POST /notifications/channels", h.channelCreate)
	admin("GET /notifications/channels/{id}", h.channelShow)
	admin("POST /notifications/channels/{id}", h.channelUpdate)
	admin("POST /notifications/channels/{id}/enabled", h.channelSetEnabled)
	admin("POST /notifications/channels/{id}/delete", h.channelDelete)
	admin("POST /notifications/channels/{id}/test", h.channelTest)
	admin("POST /notifications/channels/{id}/secret", h.channelRotateSecret)
	admin("POST /notifications/history/{id}/retry", h.notificationRetry)
	admin("GET /settings", h.settings)
	admin("POST /settings/retention", h.settingsRetention)
	authed.HandleFunc("/", h.notFound)
	mux.Handle("/", h.requireUser(authed))

	cop := http.NewCrossOriginProtection()
	h.handler = cop.Handler(h.withCSRF(h.withSession(mux)))
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.handler.ServeHTTP(w, r)
}

func cacheStatic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		next.ServeHTTP(w, r)
	})
}

// ---- templates ----

var pageNames = []string{
	"login", "overview", "get_started", "projects", "project_new", "project", "project_key",
	"settings", "error", "issues", "issue", "queue", "queue_jobs", "queue_job", "redis_test",
	"notifications", "notification_channel", "notification_secret", "deliveries", "commands", "cache", "redis", "redis_new", "redis_target", "redis_edit", "postgres", "postgres_new", "postgres_target", "postgres_edit", "postgres_test", "typesense", "typesense_new", "typesense_target", "typesense_edit", "typesense_test", "requests", "request_route", "request_example", "queries", "query", "jobs", "job_run", "schedule",
	"outgoing", "outgoing_host", "octane",
	"login_code", "account", "account_mfa", "account_codes", "users", "audit",
}

// assetURL returns a function mapping a static path to its URL with a
// content-hash query (?v=…). Each file's URL changes whenever its bytes do, so
// browsers fetch the new copy at once despite the max-age cache header.
func assetURL() func(string) string {
	versions := map[string]string{}
	_ = fs.WalkDir(web.FS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(web.FS, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(b)
		versions[strings.TrimPrefix(p, "static/")] = hex.EncodeToString(sum[:5])
		return nil
	})
	return func(p string) string {
		if v, ok := versions[p]; ok {
			return "/static/" + p + "?v=" + v
		}
		return "/static/" + p
	}
}

func (h *Handler) parseTemplates() error {
	funcs := template.FuncMap{
		"asset":   assetURL(),
		"year":    func() int { return time.Now().UTC().Year() },
		"timeago": timeAgo,
		"ago":     func(t time.Time) string { return strings.TrimSuffix(timeAgo(t), " ago") },
		"datetime": func(t time.Time) string {
			if t.IsZero() {
				return "—"
			}
			return t.UTC().Format("2006-01-02 15:04 UTC")
		},
		"isoTime":     func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"join":        strings.Join,
		"bytes":       humanBytes,
		"uptime":      uptimeText,
		"signedBytes": signedBytes,
		"figure":      figureText,
		"compact":     compact,
		"add":         func(a, b int) int { return a + b },
		"sub":         func(a, b int) int { return a - b },
		"addInt":      func(a, b int64) int64 { return a + b },
		"percent": func(part, total int64) int64 {
			if total <= 0 {
				return 0
			}
			return min(100, (part*100+total/2)/total)
		},
		"dict": func(kv ...any) map[string]any {
			m := make(map[string]any, len(kv)/2)
			for i := 0; i+1 < len(kv); i += 2 {
				if k, ok := kv[i].(string); ok {
					m[k] = kv[i+1]
				}
			}
			return m
		},
		"hasString": slices.Contains[[]string],
		"lower":     strings.ToLower,
		"duration":  durationText,
		"waitText":  waitText,
		// compactPtr is compact for a count that can be unknown (nil).
		"compactPtr": func(n *int64) string { return compact(*n) },
		"micros":     microsText,
		"sql":        highlightSQL,
		"outcome":    outcomeLabel,
		"cronText":   cronText,
		"cronZone":   cronZone,
		"timeUntil":  timeUntil,
		// recentDays reports whether t is within the last days.
		"recentDays":      func(t time.Time, days int) bool { return time.Since(t) < time.Duration(days)*24*time.Hour },
		"scheduleTaskURL": scheduleTaskURL,
		"signed": func(n int64) string {
			if n > 0 {
				return "+" + compact(n)
			}
			if n < 0 {
				return "−" + compact(-n)
			}
			return "±0"
		},
		"auditLabel":   auditLabel,
		"triggerLabel": triggerLabel,
		"truncate": func(s string, n int) string {
			if r := []rune(s); len(r) > n {
				return string(r[:n]) + "…"
			}
			return s
		},
		// classShort and classNamespace split a PHP class name:
		// App\Jobs\SyncInvoice → "SyncInvoice" and "App\Jobs".
		"classShort": classShort,
		"classNamespace": func(class string) string {
			if i := strings.LastIndex(class, `\`); i >= 0 {
				return class[:i]
			}
			return ""
		},
		"pathOf": func(raw string) string {
			if u, err := url.Parse(raw); err == nil && u.Path != "" {
				return u.Path
			}
			return raw
		},
	}
	h.pages = make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		t, err := template.New(name).Funcs(funcs).ParseFS(web.FS,
			"templates/layout.html", "templates/partials/*.html", "templates/"+name+".html")
		if err != nil {
			return fmt.Errorf("parse template %s: %w", name, err)
		}
		h.pages[name] = t
	}
	return nil
}

// page is the data every template receives.
type page struct {
	Title       string
	Nav         string
	User        *store.User
	CSRF        string
	Version     string
	Flash       string
	SystemAlert string
	Data        any
	// Scope is the project and environment switcher, on full dashboard pages.
	Scope *scopeView
}

// IsAdmin reports whether to show the controls only admins may use. The
// routes check the role themselves.
func (p page) IsAdmin() bool { return p.User != nil && p.User.Admin() }

func (h *Handler) newPage(r *http.Request, title, nav string, data any) page {
	p := page{Title: title, Nav: nav, CSRF: csrfFrom(r.Context()), Version: h.opts.Version, Data: data}
	if h.opts.Metrics != nil {
		m := h.opts.Metrics()
		if m.QueueCapacity > 0 && m.QueueDepth >= m.QueueCapacity {
			p.SystemAlert = "Ingestion paused: the queue is full"
		}
	}
	if u, ok := userFrom(r.Context()); ok {
		p.User = &u
		if !isHTMX(r) { // fragments don't render the switcher
			sv := h.scopeView(r)
			p.Scope = &sv
		}
	}
	return p
}

// render executes a page, or one named block of it for HTMX swaps.
func (h *Handler) render(w http.ResponseWriter, status int, name, block string, p page) {
	t, ok := h.pages[name]
	if !ok {
		h.serverError(w, fmt.Errorf("unknown template %q", name))
		return
	}
	if block == "" {
		block = "layout"
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, block, p); err != nil {
		h.serverError(w, fmt.Errorf("render %s/%s: %w", name, block, err))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Pages can show one-time API keys, so nothing may be cached (D10).
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (h *Handler) serverError(w http.ResponseWriter, err error) {
	h.logger.Error("dashboard error", "error", err)
	http.Error(w, "Internal Server Error", http.StatusInternalServerError)
}

func (h *Handler) errorPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	h.render(w, status, "error", "", h.newPage(r, http.StatusText(status), "", map[string]any{
		"Status": status, "Message": message,
	}))
}

func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.errorPage(w, r, http.StatusNotFound, "There's nothing at this address.")
}

func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// ---- pages that are mostly read-only ----

func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	active, disabled, err := h.store.CountProjects(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	// Nothing to chart before the first project exists: show the setup steps.
	if active+disabled == 0 {
		h.render(w, http.StatusOK, "get_started", "", h.newPage(r, "Get started", "overview",
			map[string]any{"DSN": h.dsnHint(r)}))
		return
	}
	ctx := r.Context()
	sc, names, days, err := h.telemetryScope(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	data := map[string]any{
		"ActiveProjects": active,
		"Form":           tableForm{path: "/", Days: days},
		"RequestsURL":    tableForm{path: requestsPath, Days: days}.url(),
		"JobsURL":        jobRunForm{Days: days}.url(),
		"Names":          names,
		"ScopeName":      names[sc.ProjectID],
		"Env":            sc.Environment,
		"ShowProject":    sc.ProjectID == 0 && len(names) > 1,
		"CurrentUserID":  h.userID(r),
	}
	for _, load := range []func(context.Context, store.TelemetryScope, int, map[string]any) error{h.dashboardCharts, h.dashboardIssues, h.dashboardProjects} {
		if err := load(ctx, sc, days, data); err != nil {
			h.serverError(w, err)
			return
		}
	}
	h.render(w, http.StatusOK, "overview", "", h.newPage(r, "Dashboard", "overview", data))
}

// dashboardCharts loads the totals and charts of events, requests and jobs,
// and the activity grid. Events aren't totalled per environment, so theirs
// cover all of them.
func (h *Handler) dashboardCharts(ctx context.Context, sc store.TelemetryScope, days int, data map[string]any) error {
	// One rollup read covers the grid's weeks and every chart range.
	history, err := h.store.Trend(ctx, heatmapWeeks*7, sc.ProjectID)
	if err != nil {
		return fmt.Errorf("event trend: %w", err)
	}
	trend := history[len(history)-days:]
	title := fmt.Sprintf(" per day, last %d days", days)
	chart := newSizedBarChart("Events"+title, trend, []string{"Errors", "Failed jobs"}, jobChartW, requestChartH)
	chart.HideLegend = true // the card's heading is one
	data["Events"], data["EventsChart"], data["Heatmap"] = sumDays(trend), chart, newHeatmap(history, heatmapWeeks)

	requests, requestTrend, err := h.store.RequestOverview(ctx, sc, store.RequestWindow{Days: days}, store.RequestRoute{})
	if err != nil {
		return fmt.Errorf("request totals: %w", err)
	}
	data["Requests"], data["RequestsChart"] = requests, newRequestStatusChart("Requests"+title, requestTrend, jobChartW, dayScale)

	jobs, jobTrend, err := h.store.JobRunOverview(ctx, sc, days)
	if err != nil {
		return fmt.Errorf("job totals: %w", err)
	}
	data["Jobs"], data["JobsChart"] = jobs, newJobRunsChart("Job runs"+title, jobTrend)
	return nil
}

// sumDays totals a trend.
func sumDays(trend []store.DayCount) store.DayCount {
	var sum store.DayCount
	for _, d := range trend {
		sum.Errors += d.Errors
		sum.QueueFailures += d.QueueFailures
	}
	return sum
}

// dashboardIssues loads the latest open issues: failed jobs apart, everything
// else together, like the tabs of the Issues page.
func (h *Handler) dashboardIssues(ctx context.Context, sc store.TelemetryScope, _ int, data map[string]any) error {
	names, _ := data["Names"].(map[int64]string)
	open := store.IssueFilter{Status: store.IssueUnresolved, ProjectID: sc.ProjectID, Environment: sc.Environment}
	counts, err := h.store.CountIssues(ctx, open)
	if err != nil {
		return err
	}
	today := open
	today.NewSince = time.Now().UTC().Truncate(24 * time.Hour)
	added, err := h.store.CountIssues(ctx, today)
	if err != nil {
		return err
	}
	data["Counts"], data["NewToday"] = counts, added.Errors
	for key, list := range map[string]store.IssueFilter{
		"Exceptions": {Category: store.CategoryErrors, PerPage: 8},
		"FailedJobs": {Category: store.CategoryQueue, PerPage: 6},
	} {
		f := open
		f.Category, f.PerPage = list.Category, list.PerPage
		page, err := h.store.ListIssues(ctx, f)
		if err != nil {
			return fmt.Errorf("recent issues: %w", err)
		}
		data[key] = h.issueRows(names, page.Issues)
	}
	return nil
}

// dashboardProjects loads the projects table: every project, or the chosen one.
func (h *Handler) dashboardProjects(ctx context.Context, sc store.TelemetryScope, days int, data map[string]any) error {
	rows, err := h.projectRows(ctx, days)
	if sc.ProjectID != 0 {
		rows = slices.DeleteFunc(rows, func(row projectRow) bool { return row.Project.ID != sc.ProjectID })
	}
	data["Projects"] = rows
	return err
}

// durationText formats milliseconds for people: 340 ms, 1.2 s, 2 min 5 s,
// 3 min, 1 h 3 min.
func durationText(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%d ms", ms)
	case ms < 60_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(ms)/1000), ".0") + " s"
	case ms < 3_600_000:
		return strings.TrimSuffix(fmt.Sprintf("%d min %d s", ms/60_000, ms%60_000/1000), " 0 s")
	}
	return strings.TrimSuffix(fmt.Sprintf("%d h %d min", ms/3_600_000, ms%3_600_000/60_000), " 0 min")
}

// waitText is durationText for how long a queued job has waited, which is
// only known to about a second.
func waitText(ms *int64) string {
	if *ms < 1000 {
		return "< 1 s"
	}
	return durationText(*ms / 1000 * 1000)
}

// microsText formats a duration in microseconds, with a decimal below 10 ms.
func microsText(us int64) string {
	switch {
	case us < 1000:
		return fmt.Sprintf("%d µs", us)
	case us < 9950:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(us)/1000), ".0") + " ms"
	}
	return durationText((us + 500) / 1000)
}

// uptimeText shows whole days once a server has been up for two of them.
func uptimeText(seconds int64) string {
	if days := seconds / 86_400; days >= 2 {
		return fmt.Sprintf("%d days", days)
	}
	return durationText(seconds * 1000)
}

// heatmapWeeks is how many weeks the dashboard's activity heatmap shows.
const heatmapWeeks = 12

// ---- small helpers ----

func (h *Handler) metricsSnapshot() *ingest.Snapshot {
	if h.opts.Metrics == nil {
		return nil
	}
	s := h.opts.Metrics()
	return &s
}

// databaseSize sums the database file and its WAL.
func databaseSize(path string) int64 {
	var total int64
	for _, p := range []string{path, path + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			total += fi.Size()
		}
	}
	return total
}

func timeAgo(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute") + " ago"
	case d < 24*time.Hour:
		return plural(int(d/time.Hour), "hour") + " ago"
	default:
		return plural(int(d/(24*time.Hour)), "day") + " ago"
	}
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// signedBytes is a change in size.
func signedBytes(n int64) string {
	switch {
	case n > 0:
		return "+" + humanBytes(n)
	case n < 0:
		return "−" + humanBytes(-n)
	}
	return "±0"
}

type ctxKey int

const (
	userKey ctxKey = iota
	sessionKey
	csrfKey
)

func userFrom(ctx context.Context) (store.User, bool) {
	u, ok := ctx.Value(userKey).(store.User)
	return u, ok
}

func csrfFrom(ctx context.Context) string {
	s, _ := ctx.Value(csrfKey).(string)
	return s
}

// clientIP is the rate-limit key for login attempts.
func (h *Handler) clientIP(r *http.Request) string {
	return httpx.ClientIP(r, h.opts.TrustProxy, h.opts.ClientIPHeader)
}
