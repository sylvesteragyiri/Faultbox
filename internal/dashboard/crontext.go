package dashboard

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronText puts the cron expressions Laravel's schedule methods make into
// words: "Every 5 minutes", "Daily at 02:00". Anything else is returned as
// it is, which is better than words that are nearly right.
func cronText(expression string, repeatSeconds int) string {
	f := strings.Fields(expression)
	if len(f) != 5 {
		return expression
	}
	minute, hour, day, month, weekday := f[0], f[1], f[2], f[3], f[4]
	if strings.Join(f, " ") == "* * * * *" {
		switch {
		case repeatSeconds == 1:
			return "Every second"
		case repeatSeconds > 1:
			return fmt.Sprintf("Every %d seconds", repeatSeconds)
		}
		return "Every minute"
	}
	if repeatSeconds > 0 {
		return expression
	}
	everyDay := day == "*" && month == "*" && weekday == "*"
	if hour == "*" && everyDay {
		if n, ok := step(minute); ok {
			return "Every " + plural(n, "minute")
		}
		if m, ok := number(minute, 59); ok {
			if m == 0 {
				return "Hourly"
			}
			return fmt.Sprintf("Hourly at :%02d", m)
		}
		return expression
	}
	m, ok := number(minute, 59)
	if !ok {
		return expression
	}
	if n, ok := step(hour); ok && everyDay {
		s := "Every " + plural(n, "hour")
		if m != 0 {
			s += fmt.Sprintf(" at :%02d", m)
		}
		return s
	}
	var times []string
	for h := range strings.SplitSeq(hour, ",") {
		n, ok := number(h, 23)
		if !ok {
			return expression
		}
		times = append(times, fmt.Sprintf("%02d:%02d", n, m))
	}
	at := " at " + list(times)

	switch {
	case everyDay:
		return "Daily" + at
	case day == "*" && month == "*":
		switch weekday {
		case "1-5":
			return "Weekdays" + at
		case "6,0", "0,6":
			return "Weekends" + at
		}
		var names []string
		for d := range strings.SplitSeq(weekday, ",") {
			n, ok := number(d, 7)
			if !ok {
				return expression
			}
			names = append(names, time.Weekday(n%7).String()+"s")
		}
		return list(names) + at
	case weekday == "*":
		d, ok := number(day, 31)
		if !ok || d == 0 {
			return expression
		}
		if month == "*" {
			return fmt.Sprintf("Monthly on day %d", d) + at
		}
		if month == "1-12/3" || month == "*/3" {
			return fmt.Sprintf("Quarterly on day %d", d) + at
		}
		if mo, ok := number(month, 12); ok && mo > 0 {
			return fmt.Sprintf("Yearly on %d %s", d, time.Month(mo)) + at
		}
	}
	return expression
}

// cronZone is the timezone to show beside cronText's words: none for
// intervals, which are the same everywhere.
func cronZone(expression string, repeatSeconds int, timezone string) string {
	if s := cronText(expression, repeatSeconds); strings.HasPrefix(s, "Every ") || strings.HasPrefix(s, "Hourly") {
		return ""
	}
	return timezone
}

func number(s string, most int) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 0 && n <= most
}

// step reads */n.
func step(s string) (int, bool) {
	rest, ok := strings.CutPrefix(s, "*/")
	if !ok {
		return 0, false
	}
	n, ok := number(rest, 59)
	return n, ok && n > 1
}

// list joins words: "a", "a and b", "a, b and c".
func list(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}
