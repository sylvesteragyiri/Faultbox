package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/app"
	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// passwordCost is the bcrypt cost of every password (D9).
const passwordCost = 12

const userUsage = `usage:
  echo 'password' | faultbox user create --email EMAIL [--role admin|member]
  echo 'password' | faultbox user reset-password --email EMAIL
  faultbox user disable-mfa --email EMAIL
  faultbox user set-role --email EMAIL --role admin|member`

// userCommand manages dashboard users. It is also the way back in for someone
// who lost their password or phone: whoever can run it already controls the
// database. Passwords are read from the first line of stdin so they never
// appear in shell history or the process list.
func userCommand(name string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("user "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "email address of the user")
	role := ""
	if name == "create" || name == "set-role" {
		fallback := ""
		if name == "create" {
			fallback = store.RoleAdmin
		}
		fs.StringVar(&role, "role", fallback, "admin or member")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	run, ok := map[string]func(context.Context, *store.Store) (string, error){
		"create": func(ctx context.Context, st *store.Store) (string, error) {
			password, err := readPassword(stdin)
			if err != nil {
				return "", err
			}
			u, err := app.CreateUser(ctx, st, *email, password, role, passwordCost)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("created %s %s (id %d)", u.Role, u.Email, u.ID), auditCLI(ctx, st, "user_created", u.Email, u.Role)
		},
		"reset-password": func(ctx context.Context, st *store.Store) (string, error) {
			u, _, err := st.UserByEmail(ctx, *email)
			if err != nil {
				return "", err
			}
			password, err := readPassword(stdin)
			if err != nil {
				return "", err
			}
			hash, err := auth.HashNewPassword(password, passwordCost)
			if err != nil {
				return "", err
			}
			if err := st.SetPassword(ctx, u.ID, hash, 0); err != nil {
				return "", err
			}
			return "password reset; " + u.Email + " was logged out everywhere", auditCLI(ctx, st, "password_reset", u.Email, "")
		},
		"disable-mfa": func(ctx context.Context, st *store.Store) (string, error) {
			u, _, err := st.UserByEmail(ctx, *email)
			if err != nil {
				return "", err
			}
			if err := st.DisableTOTP(ctx, u.ID); err != nil {
				return "", err
			}
			return "two-factor login is off for " + u.Email, auditCLI(ctx, st, "mfa_disabled", u.Email, "")
		},
		"set-role": func(ctx context.Context, st *store.Store) (string, error) {
			u, _, err := st.UserByEmail(ctx, *email)
			if err != nil {
				return "", err
			}
			if err := st.SetUserRole(ctx, u.ID, role); err != nil {
				return "", err
			}
			return u.Email + " is now " + role, auditCLI(ctx, st, "role_changed", u.Email, u.Role+" to "+role)
		},
	}[name]
	if !ok || *email == "" || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, userUsage)
		return 2
	}

	path := os.Getenv("FAULTBOX_DATABASE_PATH")
	if path == "" {
		path = "faultbox.db"
	}
	ctx := context.Background()
	st, err := store.Open(ctx, path)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = st.Close() }()

	done, err := run(ctx, st)
	if errors.Is(err, store.ErrNotFound) {
		err = fmt.Errorf("no user has the email %q", *email)
	}
	if done != "" {
		_, _ = fmt.Fprintln(stdout, done)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "user %s: %v\n", name, err)
		return 1
	}
	return 0
}

func readPassword(stdin io.Reader) (string, error) {
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func auditCLI(ctx context.Context, st *store.Store, action, target, detail string) error {
	return st.AddAudit(ctx, store.AuditEntry{UserEmail: "command line", Action: action, Target: target, Detail: detail})
}
