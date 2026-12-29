package pgmon

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// Kinds of findings: rights a monitoring user must not have.
const (
	canSuperuser   = "superuser"
	canAdminister  = "attribute" // Name is what it may do
	isMember       = "member"
	ownsObjects    = "owns"
	hasGrants      = "grants"
	createsSchemas = "create_schema" // in the database Name
	createsTables  = "create_table"  // in the schema Name
	canUseTable    = "table"
)

// Finding is one right the user has and a monitoring user must not have.
type Finding struct{ Kind, Name string }

// String says what the finding means, for the form of an admin.
func (f Finding) String() string {
	switch f.Kind {
	case canSuperuser:
		return "It is a superuser."
	case canAdminister:
		return "It can " + f.Name + "."
	case isMember:
		return "It belongs to the role " + f.Name + "."
	case ownsObjects:
		return "It owns databases, tables or other objects."
	case hasGrants:
		return "It was granted rights on tables, schemas or other objects."
	case createsSchemas:
		return "It can create schemas in the database " + f.Name + "."
	case createsTables:
		return "It can create tables in the schema " + f.Name + "."
	case canUseTable:
		return "It can read or change the table " + f.Name + "."
	}
	return "It has a right that monitoring doesn't need."
}

// RightsError refuses a user that can do more than monitor. Its text is fixed;
// the findings name roles and tables, so they are only for the form.
type RightsError struct{ Findings []Finding }

func (e *RightsError) Error() string { return errTooPowerful }

// ByPublic reports whether everything found is a right that every user of the
// server has, rather than this one.
func (e *RightsError) ByPublic() bool {
	return !slices.ContainsFunc(e.Findings, func(f Finding) bool {
		return f.Kind != createsTables && f.Kind != canUseTable && f.Kind != createsSchemas
	})
}

// Fix is the SQL that takes the rights in ByPublic away, or "".
func (e *RightsError) Fix() string {
	if !e.ByPublic() {
		return ""
	}
	var out []string
	for _, f := range e.Findings {
		switch f.Kind {
		case createsTables:
			out = append(out, "REVOKE CREATE ON SCHEMA "+quoteName(f.Name)+" FROM PUBLIC;")
		case createsSchemas:
			out = append(out, "REVOKE CREATE ON DATABASE "+quoteName(f.Name)+" FROM PUBLIC;")
		case canUseTable:
			schema, table, _ := strings.Cut(f.Name, ".")
			out = append(out, "REVOKE ALL ON "+quoteName(schema)+"."+quoteName(table)+" FROM PUBLIC;")
		}
	}
	return strings.Join(out, "\n")
}

func quoteName(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// rolesSQL finds what a user may do beyond monitoring, in the whole server:
// its attributes and those of every role it can become, roles that aren't
// known to be harmless, and anything it owns or was granted, in any database.
// Being allowed to connect to a database is fine.
const rolesSQL = `/* faultbox:roles */
WITH me AS (SELECT * FROM pg_roles r WHERE pg_has_role(current_user, r.oid, 'MEMBER')),
     mine AS (SELECT d.classid, d.deptype FROM pg_shdepend d JOIN pg_roles r ON r.oid = d.refobjid
               WHERE d.refclassid = 'pg_authid'::regclass AND r.rolname = current_user)
SELECT 'superuser', '' WHERE EXISTS (SELECT 1 FROM me WHERE rolsuper)
UNION ALL SELECT 'attribute', 'create roles' WHERE EXISTS (SELECT 1 FROM me WHERE rolcreaterole)
UNION ALL SELECT 'attribute', 'create databases' WHERE EXISTS (SELECT 1 FROM me WHERE rolcreatedb)
UNION ALL SELECT 'attribute', 'copy the whole server by replication' WHERE EXISTS (SELECT 1 FROM me WHERE rolreplication)
UNION ALL SELECT 'attribute', 'bypass row security' WHERE EXISTS (SELECT 1 FROM me WHERE rolbypassrls)
UNION ALL (SELECT 'member', rolname::text FROM me WHERE rolname <> current_user
             AND rolname NOT IN ('pg_read_all_stats', 'pg_monitor', 'pg_read_all_settings', 'pg_stat_scan_tables') ORDER BY 2 LIMIT 10)
UNION ALL SELECT 'owns', '' WHERE EXISTS (SELECT 1 FROM mine WHERE deptype = 'o')
UNION ALL SELECT 'grants', '' WHERE EXISTS (SELECT 1 FROM mine WHERE deptype = 'a' AND classid <> 'pg_database'::regclass)
UNION ALL (SELECT 'create_schema', datname::text FROM pg_database WHERE has_database_privilege(oid, 'CREATE') ORDER BY 2 LIMIT 5)`

// tablesSQL finds tables the user can use in the connected database, and
// schemas it can create them in, however it got the right. Extensions often
// open theirs to everyone, so those don't count.
const tablesSQL = `/* faultbox:tables */
(SELECT 'table', n.nspname || '.' || c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
    AND has_schema_privilege(n.oid, 'USAGE')
    AND (has_table_privilege(c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE') OR has_any_column_privilege(c.oid, 'SELECT, INSERT, UPDATE'))
    AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
  ORDER BY 2 LIMIT 5)
UNION ALL
(SELECT 'create_table', nspname::text FROM pg_namespace WHERE nspname !~ '^pg_' AND has_schema_privilege(oid, 'CREATE') ORDER BY 2 LIMIT 5)`

// checkRights returns a *RightsError if the user can do more than monitor.
func checkRights(ctx context.Context, conn *sql.Conn, tables bool) error {
	found, err := findings(ctx, conn, rolesSQL)
	if err != nil {
		return err
	}
	if len(found) > 0 && found[0].Kind == canSuperuser {
		found = found[:1] // everything else follows from it
	} else if tables {
		more, err := findings(ctx, conn, tablesSQL)
		if err != nil {
			return err
		}
		found = append(found, more...)
	}
	if len(found) > 0 {
		return &RightsError{Findings: found}
	}
	return nil
}

func findings(ctx context.Context, conn *sql.Conn, query string) ([]Finding, error) {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Finding
	for rows.Next() {
		var f Finding
		if err := rows.Scan(&f.Kind, &f.Name); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
