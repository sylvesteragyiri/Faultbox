package integration

import (
	"errors"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestLastAdminStaysAdmin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	a, _ := st.CreateUser(ctx, "a@example.com", "h", store.RoleAdmin)
	b, _ := st.CreateUser(ctx, "b@example.com", "h", store.RoleMember)

	if err := st.SetUserRole(ctx, a.ID, store.RoleMember); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("demoting the last admin: %v", err)
	}
	if err := st.SetUserRole(ctx, b.ID, "owner"); err == nil {
		t.Fatal("unknown role accepted")
	}
	if err := st.SetUserRole(ctx, 999, store.RoleAdmin); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	if err := st.SetUserRole(ctx, b.ID, store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.SetUserRole(ctx, a.ID, store.RoleMember); err != nil {
		t.Fatalf("demoting one of two admins: %v", err)
	}
	if _, err := st.CreateUser(ctx, "c@example.com", "h", ""); err == nil {
		t.Fatal("a user without a role was created")
	}
}

func TestLoginChallengesExpireAndWorkOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	u, _ := st.CreateUser(ctx, "a@example.com", "h", store.RoleAdmin)
	_, hash, _ := auth.NewToken()
	if err := st.CreateLoginChallenge(ctx, u.ID, hash, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SessionUser(ctx, hash); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a challenge works as a session: %v", err)
	}
	if got, err := st.LoginChallengeUser(ctx, hash); err != nil || got.ID != u.ID {
		t.Fatalf("%+v, %v", got, err)
	}
	if ok, err := st.SpendLoginChallenge(ctx, hash); !ok || err != nil {
		t.Fatalf("first use: %t, %v", ok, err)
	}
	if ok, _ := st.SpendLoginChallenge(ctx, hash); ok {
		t.Fatal("a challenge worked twice")
	}
	_, hash, _ = auth.NewToken()
	if err := st.CreateLoginChallenge(ctx, u.ID, hash, time.Minute); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if _, err := st.LoginChallengeUser(ctx, hash); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired challenge: %v", err)
	}
}

func TestAuditLogPagesAndIsSweptAfterAYear(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	for _, action := range []string{"one", "two", "three"} {
		if err := st.AddAudit(ctx, store.AuditEntry{UserEmail: "a@example.com", Action: action}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := st.AuditLog(ctx, 0, 2)
	if err != nil || len(first) != 2 || first[0].Action != "three" {
		t.Fatalf("%+v, %v", first, err)
	}
	rest, err := st.AuditLog(ctx, first[1].ID, 2)
	if err != nil || len(rest) != 1 || rest[0].Action != "one" {
		t.Fatalf("%+v, %v", rest, err)
	}

	// Only some actions, before the limit applies.
	some, err := st.AuditLog(ctx, 0, 1, "one", "two")
	if err != nil || len(some) != 1 || some[0].Action != "two" {
		t.Fatalf("%+v, %v", some, err)
	}
	if none, err := st.AuditLog(ctx, 0, 10, "four"); err != nil || len(none) != 0 {
		t.Fatalf("%+v, %v", none, err)
	}

	sweep := func() int {
		t.Helper()
		if _, err := st.Sweep(ctx, store.Retention{ShortHours: 1, IssueDays: 1}, store.SweepOptions{Pause: -1}); err != nil {
			t.Fatal(err)
		}
		left, err := st.AuditLog(ctx, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(left)
	}
	now = now.AddDate(0, 0, 300)
	if n := sweep(); n != 3 {
		t.Fatalf("%d entries left after 300 days, want 3 whatever the retention settings", n)
	}
	now = now.AddDate(0, 0, 66)
	if n := sweep(); n != 0 {
		t.Fatalf("%d entries left after 366 days", n)
	}
}
