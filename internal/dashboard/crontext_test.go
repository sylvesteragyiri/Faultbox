package dashboard

import (
	"testing"
	"time"
)

func TestCronText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		expression string
		repeat     int
		want       string
	}{
		{"* * * * *", 0, "Every minute"},
		{"* * * * *", 1, "Every second"},
		{"* * * * *", 10, "Every 10 seconds"},
		{"*/5 * * * *", 0, "Every 5 minutes"},
		{"0 * * * *", 0, "Hourly"},
		{"17 * * * *", 0, "Hourly at :17"},
		{"0 */6 * * *", 0, "Every 6 hours"},
		{"15 */2 * * *", 0, "Every 2 hours at :15"},
		{"0 0 * * *", 0, "Daily at 00:00"},
		{"30 1,13 * * *", 0, "Daily at 01:30 and 13:30"},
		{"0 8 * * 1", 0, "Mondays at 08:00"},
		{"0 8 * * 7", 0, "Sundays at 08:00"},
		{"0 8 * * 1,3,5", 0, "Mondays, Wednesdays and Fridays at 08:00"},
		{"0 9 * * 1-5", 0, "Weekdays at 09:00"},
		{"0 9 * * 6,0", 0, "Weekends at 09:00"},
		{"0 0 1 * *", 0, "Monthly on day 1 at 00:00"},
		{"0 0 1 1-12/3 *", 0, "Quarterly on day 1 at 00:00"},
		{"0 0 1 1 *", 0, "Yearly on 1 January at 00:00"},
		// Not certain, so left alone.
		{"*/5 9-17 * * *", 0, "*/5 9-17 * * *"},
		{"0,30 * * * *", 0, "0,30 * * * *"},
		{"0 8 * * MON", 0, "0 8 * * MON"},
		{"0 0 1 * 1", 0, "0 0 1 * 1"},
		{"0 0 L * *", 0, "0 0 L * *"},
		{"*/5 * * * *", 10, "*/5 * * * *"},
		{"99 * * * *", 0, "99 * * * *"},
		{"@daily", 0, "@daily"},
		{"", 0, ""},
	} {
		if got := cronText(c.expression, c.repeat); got != c.want {
			t.Errorf("cronText(%q, %d) = %q, want %q", c.expression, c.repeat, got, c.want)
		}
	}
}

// A timezone only matters to a time of day.
func TestCronZone(t *testing.T) {
	for _, c := range []struct {
		expression string
		repeat     int
		want       string
	}{
		{"*/5 * * * *", 0, ""}, {"* * * * *", 10, ""}, {"15 * * * *", 0, ""},
		{"0 2 * * *", 0, "Africa/Accra"}, {"0 8 * * 1", 0, "Africa/Accra"},
		{"0 2 1-7 * *", 0, "Africa/Accra"}, // shown as it is
	} {
		if got := cronZone(c.expression, c.repeat, "Africa/Accra"); got != c.want {
			t.Errorf("cronZone(%q) = %q, want %q", c.expression, got, c.want)
		}
	}
}

func TestTimeUntil(t *testing.T) {
	for in, want := range map[time.Duration]string{
		-2 * time.Minute:            "now", // due, but not late yet
		30 * time.Second:            "in under a minute",
		5*time.Minute + time.Second: "in 5 minutes",
		3*time.Hour + time.Second:   "in 3 hours",
		72*time.Hour + time.Second:  "in 3 days",
	} {
		if got := timeUntil(time.Now().Add(in)); got != want {
			t.Errorf("timeUntil(%s) = %q, want %q", in, got, want)
		}
	}
}
