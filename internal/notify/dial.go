package notify

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var errBlockedAddress = errors.New("link-local and cloud metadata addresses are not allowed")

// awsMetadataIPv6 is the one cloud metadata address outside the link-local ranges.
var awsMetadataIPv6 = netip.MustParseAddr("fd00:ec2::254")

// newHTTPClient returns the client for webhooks and Resend. It refuses to
// connect to link-local addresses, where clouds serve instance credentials.
// Private and loopback addresses stay allowed: self-hosted receivers use them.
func newHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: checkAddress}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		// A redirect could point the signed request somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// checkAddress runs after DNS resolution on the address actually dialed, so a
// hostname that resolves to a blocked address is refused too.
func checkAddress(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap().WithZone("")
	if ip.IsLinkLocalUnicast() || ip == awsMetadataIPv6 {
		return errBlockedAddress
	}
	return nil
}
