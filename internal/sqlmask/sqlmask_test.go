package sqlmask

import (
	"strings"
	"testing"
)

func TestMaskPostgres(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ in, want string }{
		"placeholders":    {`select * from "users" where id = $1 and team = $12`, `select * from "users" where id = $1 and team = $12`},
		"quoted value":    {`select * from users where email = 'hunter2'`, `select * from users where email = ?`},
		"doubled quote":   {`select 'it''s hunter2', a`, `select ?, a`},
		"number":          {`select a from b where c = 42 limit 10`, `select a from b where c = ? limit ?`},
		"dollar quotes":   {`select $$it's hunter2$$, a`, `select ?, a`},
		"tagged quotes":   {`do $body$ select $$hunter2$$ $body$ language plpgsql`, `do ? language plpgsql`},
		"cut-off dollar":  {`do $fn$ hunter2 $$ hunter2`, `do ?`},
		"cut-off value":   {`select 'hunter2`, `select ?`},
		"nested comments": {`select a /* b /* c */ hunter2 */ from d`, `select a from d`},
		"cut-off comment": {`select a /* b /* c */ hunter2`, `select a`},
		"escape string":   {`select E'a\'hunter2' from b`, `select E?`},
		"password":        {`ALTER ROLE app PASSWORD 'hunter2'`, `ALTER ROLE app PASSWORD ?`},
		"name with $":     {`select a$b$c from d`, `select a$b$c from d`},
		"empty":           {"  \n ", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := MaskPostgres(tc.in)
			if got != tc.want || strings.Contains(got, "hunter2") {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The pass for SDK data stays as it was: it doesn't know the database.
func TestMaskKeepsStatementsWithoutValues(t *testing.T) {
	t.Parallel()
	const s = "select * from `users` where `id` = ? limit ?"
	if got := Mask(s); got != s {
		t.Errorf("got %q", got)
	}
}
