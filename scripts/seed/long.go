package main

import (
	"strings"
	"time"
)

// The Shop API's back office: many names with little traffic each, so that
// every table per name has more than one page (-long-tables-only).

var adminSections = []string{"addresses", "audits", "banners", "brands", "categories", "coupons", "customers", "exports", "payouts", "products",
	"refunds", "reviews", "roles", "shipments", "suppliers", "taxes", "warehouses"}

// adminTasks are run in every section.
var adminTasks = []string{"archive", "import", "report", "sync"}

func title(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// adminRate varies how busy the sections are, an hour.
func adminRate(i int) float64 { return 0.2 + float64(i%5)*0.15 }

func adminRequests() []requestSpec {
	var out []requestSpec
	for i, name := range adminSections {
		all, one, busy := "/admin/"+name, "/admin/"+name+"/{id}", adminRate(i)
		out = append(out,
			requestSpec{route: "GET " + all, perHour: busy * 2, durationMs: 180},
			requestSpec{route: "GET " + one, perHour: busy, durationMs: 90, clientRate: 0.02},
			requestSpec{route: "GET " + all + "/export", perHour: busy / 4, durationMs: 900, failRate: 0.02},
			requestSpec{route: "POST " + all, perHour: busy / 2, durationMs: 210, clientRate: 0.1},
			requestSpec{route: "PUT " + one, perHour: busy / 2, durationMs: 160, clientRate: 0.06},
			requestSpec{route: "DELETE " + one, perHour: busy / 5, durationMs: 70, clientRate: 0.03},
		)
	}
	return out
}

// adminTelemetry is everything else but the queries and the schedule.
// Nothing fails here: a failed notification would open an issue.
func adminTelemetry() projectTelemetry {
	t := projectTelemetry{requests: adminRequests()}
	for i, name := range adminSections {
		busy, class := adminRate(i), title(name)
		for j, task := range adminTasks {
			t.commands = append(t.commands, commandSpec{command: name + ":" + task, everyHours: 24, durationMs: float64(400 * (i + j + 1))})
			t.jobs = append(t.jobs, jobSpec{job: `App\Jobs\` + class + `\` + title(task), kind: "job", queue: "default", connection: "redis", perHour: busy / 2,
				durationMs: float64(90 * (i + j + 1)), waitMs: 200, tries: 3, failRate: 0.01})
			t.notifications = append(t.notifications, notificationSpec{class: `App\Notifications\` + class + `\` + title(task) + "Finished", channel: "database", notifiable: `App\Models\Admin`, perHour: busy / 6})
			t.mails = append(t.mails, mailSpec{mailable: `App\Mail\` + class + `\` + title(task) + "Summary", mailer: "smtp", perHour: busy / 6, recipients: 1})
			t.outgoing = append(t.outgoing, outgoingSpec{host: task + "." + name + ".example.com", perHour: busy / 2, durationMs: float64(60 * (i + j + 1)), failRate: 0.01, calls: []string{"GET /v1/" + name}})
		}
		for j, key := range []string{"*", "*:permissions", "count", "filters", "list:*", "recent", "stats"} {
			t.cache = append(t.cache, cacheSpec{store: "redis", key: "admin:" + name + ":" + key, readsPerHour: busy * 20, hitRate: 0.95 - float64(j)*0.08})
		}
	}
	return t
}

func adminQueries() []querySourceSpec {
	var out []querySourceSpec
	for i, name := range adminSections {
		table, busy := "`"+name+"`", adminRate(i)
		out = append(out,
			querySourceSpec{kind: "request", name: "GET /admin/" + name, perHour: busy * 2, queries: []querySpec{
				{sql: "select count(*) as aggregate from " + table, us: 900},
				{sql: "select * from " + table + " order by `id` desc limit ? offset ?", us: 1800}}},
			querySourceSpec{kind: "request", name: "GET /admin/" + name + "/{id}", perHour: busy, queries: []querySpec{
				{sql: "select * from " + table + " where `id` = ? limit ?", us: 300}}},
			querySourceSpec{kind: "request", name: "PUT /admin/" + name + "/{id}", perHour: busy / 2, queries: []querySpec{
				{sql: "select * from " + table + " where `id` = ? limit ?", us: 300},
				{sql: "update " + table + " set `updated_at` = ? where `id` = ?", us: 1400}}},
			querySourceSpec{kind: "request", name: "DELETE /admin/" + name + "/{id}", perHour: busy / 5, queries: []querySpec{
				{sql: "delete from " + table + " where `id` = ?", us: 1100}}},
		)
	}
	return out
}

func adminSchedule() []scheduleSpec {
	var out []scheduleSpec
	for i, name := range adminSections {
		for j, task := range adminTasks {
			out = append(out, scheduleSpec{kind: "command", name: name + ":" + task, expression: "0 0 * * *", every: 24 * time.Hour, durationMs: float64(400 * (i + j + 1))})
		}
	}
	return out
}
