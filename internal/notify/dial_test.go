package notify

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/netguard"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestWebhookToMetadataAddressFailsForGood(t *testing.T) {
	t.Parallel()
	n := New(Options{})
	err := n.sendWebhook(t.Context(), store.Channel{Config: store.ChannelConfig{URL: "http://169.254.169.254/latest"}}, nil, Message{})
	var perm *permanentError
	if !errors.Is(err, netguard.ErrBlockedAddress) || !errors.As(err, &perm) {
		t.Fatalf("err = %v, want a permanent blocked-address error", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer srv.Close()
	if err := n.sendWebhook(t.Context(), store.Channel{Config: store.ChannelConfig{URL: srv.URL}}, nil, Message{}); err != nil {
		t.Fatalf("local receiver refused: %v", err)
	}
}
