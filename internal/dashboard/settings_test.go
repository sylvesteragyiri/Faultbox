package dashboard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestDiskUse(t *testing.T) {
	t.Parallel()
	policy := store.Retention{ShortHours: 48, IssueDays: 30}
	sizes := []store.TableSize{
		{Label: "Runs", Bytes: 500, Short: true, Long: true},
		{Label: "Totals", Bytes: 200, Short: true},
		{Label: "Events", Bytes: 100, Long: true},
		{Label: "Audit log", Bytes: 50, Days: 365},
	}
	use := newDiskUse(sizes, 1000, 60, policy)
	want := []diskRow{{"Runs", 500, "48 hours or 30 days"}, {"Totals", 200, "48 hours"}, {"Events", 100, "30 days"}, {"Audit log", 50, "365 days"}, {"Everything else", 90, ""}, {"Free space", 60, "reused"}}
	if !slices.Equal(use.Rows, want) || use.Largest != 500 || len(use.Small) != 0 {
		t.Errorf("%+v", use)
	}

	// Many tables: the smallest fold away, and nothing is lost.
	sizes = nil
	for i := range 12 {
		sizes = append(sizes, store.TableSize{Label: fmt.Sprint(i), Bytes: int64(20 - i)})
	}
	if use = newDiskUse(sizes, 100, 0, policy); len(use.Rows) != diskRowsShown || len(use.Small) != 4 || use.SmallBytes != 12+11+10+9 {
		t.Errorf("%+v", use) // together larger than the file: no "everything else"
	}
	if use = newDiskUse(nil, 0, 0, policy); len(use.Rows) != 0 {
		t.Errorf("%+v", use)
	}
}

func TestAuditFilters(t *testing.T) {
	t.Parallel()
	for _, a := range accountActions {
		if _, ok := auditLabels[a]; !ok {
			t.Errorf("%q has no label", a)
		}
	}
	changes := auditForm{Show: auditShowChanges}.actions()
	if len(changes)+len(accountActions) != len(auditLabels) || !slices.Contains(changes, "retention_changed") || slices.Contains(changes, "login") {
		t.Errorf("changes = %v", changes)
	}
}

func TestTableSizesAreMeasuredOnceInAWhile(t *testing.T) {
	t.Parallel()
	var (
		sizes tableSizes
		reads int
		fail  = errors.New("no")
	)
	read := func(context.Context) ([]store.TableSize, error) {
		reads++
		return []store.TableSize{{Label: "Runs", Bytes: int64(reads)}}, nil
	}
	if _, at := sizes.recent(); !at.IsZero() {
		t.Error("nothing is measured yet")
	}
	if err := sizes.measure(t.Context(), func(context.Context) ([]store.TableSize, error) { return nil, fail }); !errors.Is(err, fail) {
		t.Errorf("error = %v", err)
	}
	if _, at := sizes.recent(); !at.IsZero() {
		t.Error("a failed measurement shouldn't count")
	}
	for range 2 {
		if err := sizes.measure(t.Context(), read); err != nil {
			t.Fatal(err)
		}
	}
	if got, at := sizes.recent(); reads != 1 || at.IsZero() || len(got) != 1 || got[0].Bytes != 1 {
		t.Errorf("%d reads, %+v at %v", reads, got, at)
	}
	sizes.at = time.Now().Add(-tableSizesFor - time.Second)
	if err := sizes.measure(t.Context(), read); err != nil || reads != 2 {
		t.Errorf("an old measurement should be made again: %d reads, %v", reads, err)
	}
}
