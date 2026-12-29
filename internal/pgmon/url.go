// Package pgmon monitors PostgreSQL servers through their own statistics. It
// never reads tables, and it refuses users that could.
package pgmon

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

// maxURLLen bounds a connection URL.
const maxURLLen = 2048

const badURL = Problem("Enter a PostgreSQL URL such as postgres://faultbox:password@db:5432/postgres.")

// parseURL checks a connection URL and turns it into the driver's settings.
// They are all set here: pq.NewConfig would also read PG* environment
// variables and password files.
func parseURL(raw string) (pq.Config, error) {
	if len(raw) > maxURLLen {
		return pq.Config{}, Problem("The PostgreSQL URL must be at most 2048 bytes.")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Opaque != "" || u.Fragment != "" {
		return pq.Config{}, badURL
	}
	host := u.Hostname()
	// A path or an @ would be a local socket, a comma several servers.
	if host == "" || strings.ContainsAny(host, `/\@, `) {
		return pq.Config{}, badURL
	}
	port := uint64(5432)
	if p := u.Port(); p != "" {
		if port, err = strconv.ParseUint(p, 10, 16); err != nil || port == 0 {
			return pq.Config{}, Problem("The port in the PostgreSQL URL must be between 1 and 65535.")
		}
	}
	password, _ := u.User.Password()
	if u.User.Username() == "" || password == "" {
		return pq.Config{}, Problem("The PostgreSQL URL needs a user and a password.")
	}
	database := strings.TrimPrefix(u.Path, "/")
	if database == "" {
		database = "postgres"
	}
	cfg := pq.Config{
		Host: host, Port: uint16(port), Database: database, User: u.User.Username(), Password: password,
		ApplicationName: "faultbox", SSLSNI: true, SSLMinProtocolVersion: "TLSv1.2",
		MinProtocolVersion: "3.0", MaxProtocolVersion: "3.0", ClientEncoding: "UTF8", Datestyle: "ISO, MDY",
		Runtime: map[string]string{"default_transaction_read_only": "on", "statement_timeout": "3000", "lock_timeout": "1000"},
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return pq.Config{}, badURL
	}
	for name, values := range query {
		if name != "sslmode" || len(values) != 1 {
			return pq.Config{}, Problem("The PostgreSQL URL can only have one setting: sslmode.")
		}
	}
	switch mode := query.Get("sslmode"); mode {
	case "", "require":
		cfg.SSLMode = pq.SSLModeRequire
	case "verify-full":
		cfg.SSLMode, cfg.SSLRootCert = pq.SSLModeVerifyFull, "system"
	case "disable":
		cfg.SSLMode = pq.SSLModeDisable
	default:
		return pq.Config{}, Problem("The sslmode in the PostgreSQL URL must be verify-full, require or disable.")
	}
	return cfg, nil
}

// CheckURL reports what is wrong with a connection URL, without connecting.
func CheckURL(raw string) error {
	_, err := parseURL(raw)
	return err
}
