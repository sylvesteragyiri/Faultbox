package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// retention returns the policy in force: Settings page values over the
// environment's.
func (h *Handler) retention(ctx context.Context) (store.Retention, error) {
	return h.store.Retention(ctx, h.opts.ShortRetentionHours, h.opts.RetentionDays)
}

// retentionForm is the Settings page's retention section.
type retentionForm struct {
	ShortHours string // as entered, so a rejected value is shown again
	IssueDays  string
	Error      string
	// Impact lists what saving would delete at the next sweep. When it is
	// set, the page asks for confirmation before saving.
	Impact      []store.PrunedCount
	ImpactTotal int64
}

// ShortOptions are the short-lived retention choices: 24 and 48 hours, and
// the values in use or from the environment if they differ.
func (f retentionForm) ShortOptions(policy store.Retention, envHours int) []int {
	opts := []int{24, 48}
	for _, v := range []int{policy.ShortHours, envHours} {
		if v >= store.MinShortRetentionHours && v <= store.MaxShortRetentionHours && !slices.Contains(opts, v) {
			opts = append(opts, v)
		}
	}
	slices.Sort(opts)
	return opts
}

// Selected reports whether hours is the form's short-lived value.
func (f retentionForm) Selected(hours int) bool { return f.ShortHours == strconv.Itoa(hours) }

func (h *Handler) settings(w http.ResponseWriter, r *http.Request) {
	pg, ok := h.settingsPage(w, r, nil)
	if !ok {
		return
	}
	switch r.URL.Query().Get("saved") {
	case "retention":
		pg.Flash = "Retention saved. It applies from the next sweep, within 10 minutes."
	case "reset":
		pg.Flash = "Retention reset to the environment's values."
	}
	h.render(w, http.StatusOK, "settings", "", pg)
}

// settingsPage loads the Settings page. form is the retention section as
// submitted, or nil for the saved values. It writes the error response
// itself and returns false.
func (h *Handler) settingsPage(w http.ResponseWriter, r *http.Request, form *retentionForm) (page, bool) {
	ctx := r.Context()
	version, err := h.store.SchemaVersion(ctx)
	if err != nil {
		h.serverError(w, err)
		return page{}, false
	}
	users, err := h.store.CountUsers(ctx)
	if err != nil {
		h.serverError(w, err)
		return page{}, false
	}
	policy, err := h.retention(ctx)
	if err != nil {
		h.serverError(w, err)
		return page{}, false
	}
	// Measuring reads every table, so the page only asks for it once it is
	// on screen, unless a recent measurement will do.
	if r.URL.Query().Get("disk") == "1" {
		if err := h.tables.measure(ctx, h.store.PrunedTableSizes); err != nil {
			h.serverError(w, err)
			return page{}, false
		}
	}
	sizes, measured := h.tables.recent()
	if form == nil {
		form = &retentionForm{ShortHours: strconv.Itoa(policy.ShortHours), IssueDays: strconv.Itoa(policy.IssueDays)}
	}
	envShort, envDays := h.envRetention()
	total := databaseSize(h.store.Path())
	free, err := h.store.FreeBytes(ctx)
	if err != nil {
		h.serverError(w, err)
		return page{}, false
	}
	disk := newDiskUse(sizes, total, free, policy)
	return h.newPage(r, "Settings", "settings", map[string]any{
		"SchemaVersion": version,
		"DatabasePath":  h.store.Path(),
		"DatabaseSize":  total,
		"Retention":     policy,
		"EnvShortHours": envShort,
		"EnvIssueDays":  envDays,
		"Form":          form,
		"Disk":          disk,
		"Measured":      measured, // zero: not yet
		"Users":         users,
		"Ingest":        h.metricsSnapshot(),
	}), true
}

// tableSizesFor is how long measured table sizes are shown.
const tableSizesFor = 10 * time.Minute

// tableSizes keeps the last measurement of the tables' sizes. It is safe for
// concurrent use.
type tableSizes struct {
	measuring sync.Mutex // one measurement at a time
	mu        sync.Mutex // guards the fields below, never held while measuring
	sizes     []store.TableSize
	at        time.Time
}

// recent returns the last measurement and when it was made. The time is zero
// if there is none, or it is too old.
func (t *tableSizes) recent() ([]store.TableSize, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.at) > tableSizesFor {
		return nil, time.Time{}
	}
	return t.sizes, t.at
}

// measure makes sure there is a recent measurement.
func (t *tableSizes) measure(ctx context.Context, read func(context.Context) ([]store.TableSize, error)) error {
	t.measuring.Lock()
	defer t.measuring.Unlock()
	if _, at := t.recent(); !at.IsZero() {
		return nil // someone else just did
	}
	sizes, err := read(ctx)
	if err != nil {
		return fmt.Errorf("table sizes: %w", err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sizes, t.at = sizes, time.Now()
	return nil
}

// diskRow is one kind of data and the disk it uses.
type diskRow struct {
	Label string
	Bytes int64
	Kept  string // for how long; empty for the rest
}

// diskUse is what fills the database.
type diskUse struct {
	Rows       []diskRow // the largest tables, then what they don't account for
	Small      []diskRow // the others, folded away
	SmallBytes int64
	Largest    int64 // a full bar
}

// diskRowsShown is how many tables the page lists before folding the rest.
const diskRowsShown = 8

// newDiskUse sorts the tables, largest first as they come, into the ones to
// show and the rest. free is the file's unused part. Everything else is
// issues, accounts and settings, and what SQLite has yet to write back.
func newDiskUse(sizes []store.TableSize, total, free int64, policy store.Retention) diskUse {
	short, long := plural(policy.ShortHours, "hour"), plural(policy.IssueDays, "day")
	var use diskUse
	rest := total - free
	for i, t := range sizes {
		row := diskRow{Label: t.Label, Bytes: t.Bytes, Kept: long}
		switch {
		case t.Days > 0:
			row.Kept = plural(t.Days, "day")
		case t.Short && t.Long:
			row.Kept = short + " or " + long
		case t.Short:
			row.Kept = short
		}
		rest -= t.Bytes
		use.Largest = max(use.Largest, t.Bytes)
		if i < diskRowsShown {
			use.Rows = append(use.Rows, row)
			continue
		}
		use.Small = append(use.Small, row)
		use.SmallBytes += t.Bytes
	}
	for _, row := range []diskRow{{Label: "Everything else", Bytes: rest}, {Label: "Free space", Bytes: free, Kept: "reused"}} {
		if row.Bytes > 0 {
			use.Rows, use.Largest = append(use.Rows, row), max(use.Largest, row.Bytes)
		}
	}
	return use
}

// envRetention is the environment's retention, with the defaults applied.
func (h *Handler) envRetention() (shortHours, days int) {
	shortHours, days = h.opts.ShortRetentionHours, h.opts.RetentionDays
	if shortHours < store.MinShortRetentionHours || shortHours > store.MaxShortRetentionHours {
		shortHours = store.DefaultShortRetentionHours
	}
	if days < store.MinIssueRetentionDays || days > store.MaxIssueRetentionDays {
		days = store.DefaultIssueRetentionDays
	}
	return shortHours, days
}

// settingsRetention saves the retention section. A change that would
// delete data is shown with an estimate first and saved only once
// confirmed; reset forgets the saved values.
func (h *Handler) settingsRetention(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		h.errorPage(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	ctx := r.Context()
	if r.PostFormValue("reset") == "1" {
		if err := h.store.ResetRetention(ctx); err != nil {
			h.serverError(w, err)
			return
		}
		h.audit(r, "retention_from_env", "", "")
		http.Redirect(w, r, "/settings?saved=reset", http.StatusSeeOther)
		return
	}

	form := &retentionForm{
		ShortHours: strings.TrimSpace(r.PostFormValue("short_hours")),
		IssueDays:  strings.TrimSpace(r.PostFormValue("issue_days")),
	}
	fail := func(message string) {
		form.Error = message
		if pg, ok := h.settingsPage(w, r, form); ok {
			h.render(w, http.StatusUnprocessableEntity, "settings", "", pg)
		}
	}
	short, errShort := strconv.Atoi(form.ShortHours)
	days, errDays := strconv.Atoi(form.IssueDays)
	if errShort != nil || errDays != nil {
		fail("Enter whole numbers: hours for short-lived data, days for issues and history.")
		return
	}
	if err := store.ValidateRetention(short, days); err != nil {
		msg := err.Error()
		if errors.Is(err, store.ErrRetentionInvalid) {
			msg = strings.TrimPrefix(msg, store.ErrRetentionInvalid.Error()+": ")
		}
		fail(strings.ToUpper(msg[:1]) + msg[1:] + ".")
		return
	}

	if r.PostFormValue("confirm") != "1" {
		impact, err := h.store.RetentionImpact(ctx, store.Retention{ShortHours: short, IssueDays: days})
		if err != nil {
			h.serverError(w, err)
			return
		}
		// Only what the change itself adds: rows the current policy would
		// delete anyway at the next sweep don't need a warning.
		current, err := h.retention(ctx)
		if err != nil {
			h.serverError(w, err)
			return
		}
		before, err := h.store.RetentionImpact(ctx, current)
		if err != nil {
			h.serverError(w, err)
			return
		}
		form.Impact, form.ImpactTotal = impactDiff(impact, before)
		if form.ImpactTotal > 0 {
			pg, ok := h.settingsPage(w, r, form)
			if ok {
				h.render(w, http.StatusOK, "settings", "", pg)
			}
			return
		}
	}
	if err := h.store.SaveRetention(ctx, short, days); err != nil {
		h.serverError(w, err)
		return
	}
	h.audit(r, "retention_changed", "", fmt.Sprintf("%d hours, %d days", short, days))
	http.Redirect(w, r, "/settings?saved=retention", http.StatusSeeOther)
}

// impactDiff subtracts what the current policy deletes anyway.
func impactDiff(next, current []store.PrunedCount) ([]store.PrunedCount, int64) {
	already := map[string]int64{}
	for _, c := range current {
		already[c.Label] = c.Rows
	}
	var (
		out   []store.PrunedCount
		total int64
	)
	for _, c := range next {
		if n := c.Rows - already[c.Label]; n > 0 {
			out = append(out, store.PrunedCount{Label: c.Label, Rows: n})
			total += n
		}
	}
	return out, total
}
