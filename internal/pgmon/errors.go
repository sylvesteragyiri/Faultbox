package pgmon

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"

	"github.com/lib/pq"
	"github.com/lib/pq/pqerror"

	"github.com/sylvesteragyiri/faultbox/internal/netguard"
)

// Problem is why a check failed: a fixed sentence, safe to store, log and
// show. PostgreSQL's own messages contain names of users, hosts and tables.
type Problem string

func (p Problem) Error() string { return string(p) }

// ServerFull is not a failure to reach the server: it answered that every
// connection is in use.
const ServerFull = Problem("The server is full: every connection is in use, so Faultbox couldn't connect either.")

const (
	errTimeout     = Problem("PostgreSQL did not respond in time.")
	errNoStats     = Problem("The user can't see the server's statistics. Run: GRANT pg_read_all_stats TO the user.")
	errTooPowerful = "The user can do more than monitor, so Faultbox doesn't use it."
	errUndecrypted = Problem("The saved PostgreSQL URL could not be decrypted. FAULTBOX_SECRET may have changed, so enter the URL again.")
)

// explain turns any error of a check into a Problem or a *RightsError.
func explain(err error) error {
	var (
		problem Problem
		rights  *RightsError
		server  *pq.Error
	)
	switch {
	case errors.As(err, &problem):
		return problem
	case errors.As(err, &rights):
		return rights
	case errors.As(err, &server):
		return explainServer(server)
	case errors.Is(err, netguard.ErrBlockedAddress):
		return Problem("Link-local and cloud metadata addresses are not allowed.")
	case errors.Is(err, pq.ErrSSLNotSupported):
		return Problem("The server doesn't offer TLS. On a private network, add ?sslmode=disable to the URL.")
	}
	var (
		dnsErr    *net.DNSError
		verifyErr *tls.CertificateVerificationError
		hostErr   x509.HostnameError
		caErr     x509.UnknownAuthorityError
		opErr     *net.OpError
	)
	switch {
	case errors.As(err, &dnsErr):
		return Problem("The PostgreSQL host name could not be resolved.")
	case errors.As(err, &verifyErr), errors.As(err, &hostErr), errors.As(err, &caErr):
		return Problem("The server's TLS certificate could not be verified.")
	case netguard.IsTimeout(err), errors.Is(err, net.ErrClosed): // a check that ran out of time closes the connection
		return errTimeout
	case netguard.IsRefused(err):
		return Problem("PostgreSQL refused the connection. Check the host and port.")
	case netguard.IsClosed(err):
		return Problem("PostgreSQL closed the connection.")
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return Problem("Could not connect to PostgreSQL.")
	}
	return Problem("The PostgreSQL check failed.")
}

func explainServer(err *pq.Error) error {
	switch err.Code {
	case pqerror.TooManyConnections:
		// The same code is used for a role's and a database's own limit. The
		// text is only used to choose a sentence; in another language it's the general one.
		if strings.HasPrefix(err.Message, "too many connections for role") {
			return Problem("The monitoring user has used up its own connection limit.")
		}
		if strings.HasPrefix(err.Message, "too many connections for database") {
			return Problem("The database in the URL has reached its own connection limit.")
		}
		return ServerFull
	case pqerror.InvalidPassword:
		return Problem("PostgreSQL rejected the user or password.")
	case pqerror.InvalidAuthorizationSpecification:
		return Problem("PostgreSQL doesn't let this user connect from Faultbox's address or this way. Check pg_hba.conf.")
	case pqerror.InvalidCatalogName:
		return Problem("The database in the URL doesn't exist.")
	case pqerror.InsufficientPrivilege:
		return Problem("The user isn't allowed to connect to the database in the URL, or to read its statistics.")
	case pqerror.CannotConnectNow:
		return Problem("PostgreSQL is starting up or shutting down.")
	case pqerror.QueryCanceled, "55P03": // statement or lock timeout
		return errTimeout
	case pqerror.ProtocolViolation:
		return Problem("The server refused Faultbox's settings. Connect to PostgreSQL itself, not to a pooler such as PgBouncer.")
	}
	return Problem("PostgreSQL returned an error.")
}
