package notify

import (
	"net"
	"net/http"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/netguard"
)

// newHTTPClient returns the client for webhooks and Resend. It refuses to
// connect to link-local addresses, where clouds serve instance credentials.
// Private and loopback addresses stay allowed: self-hosted receivers use them.
func newHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: netguard.CheckAddress}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		// A redirect could point the signed request somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
