package notify

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Typesense describes an alert about a monitored Typesense server. Which
// figures are set depends on the rule.
type Typesense struct {
	Server    string `json:"server"`
	Rule      string `json:"rule"` // unreachable, unhealthy, memory, disk or slow
	Recovered bool   `json:"recovered"`
	Reason    string `json:"reason,omitempty"`  // why it can't be checked
	Problem   string `json:"problem,omitempty"` // out_of_memory, out_of_disk, not_ready or no_leader

	UsedBytes  int64 `json:"used_bytes,omitempty"`
	TotalBytes int64 `json:"total_bytes,omitempty"`
	Percent    int64 `json:"percent,omitempty"`
	Threshold  int64 `json:"threshold,omitempty"`

	SearchMs float64 `json:"search_ms,omitempty"` // average
	LimitMs  int     `json:"limit_ms,omitempty"`

	URL string `json:"url,omitempty"`
}

// TypesenseAlert records and queues an alert about a server for every enabled
// channel. The Typesense collector decides when.
func (n *Notifier) TypesenseAlert(ctx context.Context, targetID int64, a Typesense) error {
	a.URL = n.serverURL("typesense", targetID)
	return n.serverAlert(ctx, "Typesense", func(channel string) Message { return typesenseMessage(channel, a) })
}

// typesenseProblems say what is wrong with a server that answers: in a title,
// and what it means.
var typesenseProblems = map[string][2]string{
	store.TypesenseOutOfMemory: {"is out of memory", "It refuses new and changed records until memory is free. Searches still work."},
	store.TypesenseOutOfDisk:   {"is out of disk space", "It refuses new and changed records until there is room. Searches still work."},
	store.TypesenseNoLeader:    {"has no leader", "Its cluster can't agree on a leader, so records can't be added or changed."},
	store.TypesenseNotReady:    {"isn't ready", "It is still loading its data or lags behind, so searches may be refused."},
}

func typesenseMessage(channel string, a Typesense) Message {
	name := "Typesense " + a.Server
	title, detail := "", ""
	switch {
	case a.Recovered && a.Rule == store.TypesenseUnhealthy:
		title = name + " is healthy again"
	case a.Recovered:
		title = name + " can be checked again"
	case a.Rule == store.TypesenseUnhealthy:
		title = name + " " + typesenseProblems[a.Problem][0]
	case a.Rule == store.TypesenseMemory:
		title, detail = name+" is running out of memory", a.usage()
	case a.Rule == store.TypesenseDisk:
		title, detail = name+" is running out of disk space", a.usage()
	case a.Rule == store.TypesenseSlow:
		title, detail = "Slow searches on "+name, "average of "+a.searchTime()
	default:
		title, detail = name+" can't be checked", strings.TrimSuffix(a.Reason, ".")
	}
	subject := "[Faultbox] " + title
	if detail != "" {
		subject += ": " + detail
	}
	return Message{Trigger: store.TriggerThreshold, Title: oneLine(title, 120), Channel: channel, Typesense: &a, Subject: oneLine(subject, 200)}
}

func (a Typesense) usage() string {
	return fmt.Sprintf("%s of %s in use (%d%%)", byteText(a.UsedBytes), byteText(a.TotalBytes), a.Percent)
}

func (a Typesense) searchTime() string {
	if a.SearchMs < 10 {
		return strconv.FormatFloat(a.SearchMs, 'f', 1, 64) + " ms"
	}
	return waitText(int64(a.SearchMs))
}

// text renders the body of the alert's email, up to the signature.
func (a Typesense) text() string {
	var b strings.Builder
	switch {
	case a.Recovered && a.Rule == store.TypesenseUnhealthy:
		fmt.Fprintf(&b, "The Typesense server %s is healthy again.\n", a.Server)
	case a.Recovered:
		fmt.Fprintf(&b, "Faultbox can check the Typesense server %s again.\n", a.Server)
	case a.Rule == store.TypesenseUnhealthy:
		p := typesenseProblems[a.Problem]
		fmt.Fprintf(&b, "The Typesense server %s %s.\n\n%s\n", a.Server, p[0], p[1])
	case a.Rule == store.TypesenseMemory:
		fmt.Fprintf(&b, "The Typesense server %s is running out of memory.\n\nMemory:      %s\nAlert from:  %d%%\n\n", a.Server, a.usage(), a.Threshold)
		b.WriteString("Typesense keeps its whole index in memory. When none is left, it refuses new records, or the operating system ends it.\n")
	case a.Rule == store.TypesenseDisk:
		fmt.Fprintf(&b, "The Typesense server %s is running out of disk space.\n\nDisk:        %s\nAlert from:  %d%%\n", a.Server, a.usage(), a.Threshold)
	case a.Rule == store.TypesenseSlow:
		fmt.Fprintf(&b, "Searches on the Typesense server %s have been slow for several checks in a row.\n\nAverage:     %s\nLimit:       %d ms\n", a.Server, a.searchTime(), a.LimitMs)
	default:
		fmt.Fprintf(&b, "Faultbox can't check the Typesense server %s.\n\nReason: %s\n", a.Server, a.Reason)
	}
	if a.URL != "" {
		b.WriteString("\nOpen in Faultbox: " + a.URL + "\n")
	}
	switch {
	case a.Recovered:
	case a.Rule == store.TypesenseUnreachable:
		b.WriteString("\nThis is sent once. You'll hear when it works again.\n")
	case a.Rule == store.TypesenseUnhealthy:
		b.WriteString("\nThis is sent once. You'll hear when it's healthy again.\n")
	default:
		b.WriteString("\nThis is sent once. You'll hear about it again if it gets worse, or comes back after 15 minutes without the problem.\n")
	}
	return b.String()
}
