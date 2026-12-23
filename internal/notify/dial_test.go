package notify

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestCheckAddress(t *testing.T) {
	t.Parallel()
	for address, blocked := range map[string]bool{
		"169.254.169.254:80":          true,
		"[::ffff:169.254.169.254]:80": true,
		"[fe80::1%eth0]:80":           true,
		"[fd00:ec2::254]:80":          true,
		"127.0.0.1:80":                false,
		"192.168.1.10:8080":           false,
		"[2001:db8::1]:443":           false,
	} {
		if err := checkAddress("tcp", address, nil); errors.Is(err, errBlockedAddress) != blocked {
			t.Errorf("checkAddress(%s) = %v, want blocked %t", address, err, blocked)
		}
	}
}

func TestWebhookToMetadataAddressFailsForGood(t *testing.T) {
	t.Parallel()
	n := New(Options{})
	err := n.sendWebhook(t.Context(), store.Channel{Config: store.ChannelConfig{URL: "http://169.254.169.254/latest"}}, nil, Message{})
	var perm *permanentError
	if !errors.Is(err, errBlockedAddress) || !errors.As(err, &perm) {
		t.Fatalf("err = %v, want a permanent blocked-address error", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer srv.Close()
	if err := n.sendWebhook(t.Context(), store.Channel{Config: store.ChannelConfig{URL: srv.URL}}, nil, Message{}); err != nil {
		t.Fatalf("local receiver refused: %v", err)
	}
}
