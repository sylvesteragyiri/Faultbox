package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestUserCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "faultbox.db")
	t.Setenv("FAULTBOX_DATABASE_PATH", path)
	run := func(want int, stdin, name string, args ...string) {
		t.Helper()
		var out, errOut bytes.Buffer
		if got := userCommand(name, args, strings.NewReader(stdin), &out, &errOut); got != want {
			t.Fatalf("user %s %v: exit %d, want %d: %s%s", name, args, got, want, out.String(), errOut.String())
		}
	}
	run(0, "first-long-password\n", "create", "--email", "a@example.com")
	run(0, "first-long-password\n", "create", "--email", "m@example.com", "--role", "member")
	run(1, "first-long-password\n", "create", "--email", "x@example.com", "--role", "owner")
	run(1, "short\n", "reset-password", "--email", "a@example.com")
	run(1, "second-long-password\n", "reset-password", "--email", "nobody@example.com")
	run(0, "second-long-password\n", "reset-password", "--email", "a@example.com")
	run(1, "", "set-role", "--email", "a@example.com", "--role", "member") // the last admin
	run(0, "", "set-role", "--email", "m@example.com", "--role", "admin")
	run(0, "", "disable-mfa", "--email", "a@example.com")
	run(2, "", "disable-mfa")
	run(2, "", "explode", "--email", "a@example.com")

	st, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	a, hash, err := st.UserByEmail(t.Context(), "a@example.com")
	if err != nil || !a.Admin() || !auth.CheckPassword(hash, "second-long-password") {
		t.Errorf("a = %+v, %v", a, err)
	}
	if m, _, err := st.UserByEmail(t.Context(), "m@example.com"); err != nil || !m.Admin() {
		t.Errorf("m = %+v, %v", m, err)
	}
	if log, err := st.AuditLog(t.Context(), 0, 10); err != nil || len(log) != 5 {
		t.Errorf("%d audit entries, %v; want 5", len(log), err)
	}
}
