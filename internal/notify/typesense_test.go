package notify

import (
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestTypesenseAlertText(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		a       Typesense
		subject string
		want    []string
		not     string
	}{
		"unreachable": {Typesense{Rule: store.TypesenseUnreachable, Reason: "Typesense did not respond in time."},
			"[Faultbox] Typesense Main can't be checked: Typesense did not respond in time",
			[]string{"Reason: Typesense did not respond in time.", "when it works again", "Open in Faultbox: https://x/typesense/1", `"Ops" channel`}, "Limit:"},
		"reachable": {Typesense{Rule: store.TypesenseUnreachable, Recovered: true},
			"[Faultbox] Typesense Main can be checked again", []string{"can check the Typesense server Main again"}, "sent once"},
		"out of disk": {Typesense{Rule: store.TypesenseUnhealthy, Problem: store.TypesenseOutOfDisk},
			"[Faultbox] Typesense Main is out of disk space", []string{"refuses new and changed records", "when it's healthy again"}, "Alert from"},
		"healthy": {Typesense{Rule: store.TypesenseUnhealthy, Recovered: true},
			"[Faultbox] Typesense Main is healthy again", []string{"Main is healthy again"}, "sent once"},
		"memory": {Typesense{Rule: store.TypesenseMemory, UsedBytes: 14 << 30, TotalBytes: 16 << 30, Percent: 87, Threshold: 80},
			"[Faultbox] Typesense Main is running out of memory: 14.0 GB of 16.0 GB in use (87%)", []string{"Alert from:  80%", "whole index in memory"}, "Disk"},
		"disk": {Typesense{Rule: store.TypesenseDisk, UsedBytes: 95 << 30, TotalBytes: 100 << 30, Percent: 95, Threshold: 95},
			"[Faultbox] Typesense Main is running out of disk space: 95.0 GB of 100.0 GB in use (95%)", []string{"Alert from:  95%"}, "index in memory"},
		"slow": {Typesense{Rule: store.TypesenseSlow, SearchMs: 7.25, LimitMs: 5},
			"[Faultbox] Slow searches on Typesense Main: average of 7.2 ms", []string{"Average:     7.2 ms", "Limit:       5 ms"}, "Reason"},
	} {
		tt.a.Server, tt.a.URL = "Main", "https://x/typesense/1"
		m := typesenseMessage("Ops", tt.a)
		if m.Subject != tt.subject {
			t.Errorf("%s: subject %q", name, m.Subject)
		}
		text := m.text()
		for _, want := range tt.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: missing %q in\n%s", name, want, text)
			}
		}
		if strings.Contains(text, tt.not) {
			t.Errorf("%s: has %q in\n%s", name, tt.not, text)
		}
	}
	for _, problem := range []string{store.TypesenseOutOfMemory, store.TypesenseOutOfDisk, store.TypesenseNotReady, store.TypesenseNoLeader} {
		if p := typesenseProblems[problem]; p[0] == "" || p[1] == "" {
			t.Errorf("%s has no text", problem)
		}
	}
}
