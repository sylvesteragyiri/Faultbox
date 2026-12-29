package integration

import (
	"errors"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestPostgresTargets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	if got, err := st.PostgresTargets(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty list = %+v, %v", got, err)
	}
	id, err := st.SavePostgresTarget(ctx, store.PostgresTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{Name: "Main", Endpoint: []byte("other")}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate name error = %v", err)
	}
	// Saving without an endpoint keeps the sealed one.
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{ID: id, Name: "Renamed", AlertEnabled: true}); err != nil {
		t.Fatal(err)
	}
	got, err := st.PostgresTargets(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("targets = %+v, %v", got, err)
	}
	if g := got[0]; g.Name != "Renamed" || string(g.Endpoint) != "sealed" || g.Enabled || !g.AlertEnabled || g.CreatedAt.IsZero() || !g.LastChecked.IsZero() {
		t.Fatalf("after rename = %+v", g)
	}
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{ID: id, Name: "Renamed", Endpoint: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.PostgresTargets(ctx); err != nil || string(got[0].Endpoint) != "new" {
		t.Fatalf("after a new endpoint = %+v, %v", got, err)
	}
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{ID: id + 100, Name: "Missing"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing server error = %v", err)
	}
}
