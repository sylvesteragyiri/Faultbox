// Package netguard holds what Faultbox's own outgoing connections share: the
// addresses they must not reach, and telling network failures apart.
package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"syscall"
)

// ErrBlockedAddress is why a connection to such an address fails.
var ErrBlockedAddress = errors.New("link-local and cloud metadata addresses are not allowed")

// awsMetadataIPv6 is the one cloud metadata address outside the link-local ranges.
var awsMetadataIPv6 = netip.MustParseAddr("fd00:ec2::254")

// CheckAddress is a net.Dialer's Control. It refuses link-local addresses,
// where clouds serve instance credentials. It runs after DNS resolution on the
// address actually dialed, so a hostname that resolves to one is refused too.
// Private and loopback addresses stay allowed: self-hosted servers use them.
func CheckAddress(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap().WithZone("")
	if ip.IsLinkLocalUnicast() || ip == awsMetadataIPv6 {
		return ErrBlockedAddress
	}
	return nil
}

// Windows reports socket errors as WSA codes rather than POSIX errno values.
const (
	wsaConnReset   syscall.Errno = 10054
	wsaConnRefused syscall.Errno = 10061
)

// IsTimeout reports whether err is a timeout, of the network or a context.
func IsTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

// IsRefused reports whether nothing listens at the address.
func IsRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaConnRefused)
}

// IsReset reports whether the other side dropped the connection.
func IsReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, wsaConnReset)
}

// IsClosed reports whether the connection ended before the answer did.
func IsClosed(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || IsReset(err)
}

// Explain says in a fixed sentence why server couldn't be reached. The error
// itself can contain addresses. It returns "" for one it doesn't know.
func Explain(err error, server string) string {
	var (
		dnsErr    *net.DNSError
		verifyErr *tls.CertificateVerificationError
		hostErr   x509.HostnameError
		caErr     x509.UnknownAuthorityError
		opErr     *net.OpError
	)
	switch {
	case errors.Is(err, ErrBlockedAddress):
		return "Link-local and cloud metadata addresses are not allowed."
	case errors.As(err, &dnsErr):
		return "The " + server + " host name could not be resolved."
	case errors.As(err, &verifyErr), errors.As(err, &hostErr), errors.As(err, &caErr):
		return "The server's TLS certificate could not be verified."
	case IsTimeout(err):
		return server + " did not respond in time."
	case IsRefused(err):
		return server + " refused the connection. Check the host and port."
	case IsClosed(err):
		return server + " closed the connection."
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "Could not connect to " + server + "."
	}
	return ""
}
