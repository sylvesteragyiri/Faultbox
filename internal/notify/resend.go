package notify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// ResendURL is the Resend API's send-email endpoint.
const ResendURL = "https://api.resend.com/emails"

type resendEmail struct {
	From    string            `json:"from"`
	To      []string          `json:"to"`
	Subject string            `json:"subject"`
	Text    string            `json:"text"`
	Headers map[string]string `json:"headers"`
}

// sendResend delivers an email through the Resend web API.
func (n *Notifier) sendResend(ctx context.Context, c store.Channel, apiKey string, msg Message) error {
	if apiKey == "" {
		return permanent(errors.New("the channel has no Resend API key"))
	}
	from, err := mail.ParseAddress(c.Config.From)
	if err != nil {
		return permanent(fmt.Errorf("invalid From address: %w", err))
	}
	body, err := json.Marshal(resendEmail{
		From: resendAddress(from), To: c.Config.To, Subject: oneLine(msg.Subject, 200), Text: msg.text(),
		Headers: map[string]string{"Auto-Submitted": "auto-generated", EventHeader: msg.Trigger},
	})
	if err != nil {
		return permanent(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.opts.ResendURL, bytes.NewReader(body))
	if err != nil {
		return permanent(err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Faultbox/"+n.opts.Version) // Resend refuses requests without one
	req.Header.Set("Idempotency-Key", resendKey(msg, body))
	resp, err := n.opts.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("Resend request failed: %w", err) //nolint:staticcheck // ST1005: a product name
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resendError(resp, reply)
}

// resendKey identifies one alert to Resend, which drops repeats for 24 hours:
// a retry after a lost reply doesn't send the email twice. The body is part of
// the key because Resend refuses a known key with different content, as after
// the channel's recipients change between attempts. The time the alert was
// raised keeps apart installs that share a Resend account.
func resendKey(msg Message, body []byte) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d.", msg.raisedAt.UnixMilli())
	h.Write(body)
	return "faultbox-" + strconv.FormatInt(msg.DeliveryID, 10) + "-" + hex.EncodeToString(h.Sum(nil)[:16])
}

// resendAddress formats a sender as Name <address>. Unlike an email header,
// JSON takes the name as it is, without encoding.
func resendAddress(a *mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(a.Name) + `" <` + a.Address + `>`
}

// resendError turns a refusal into an error for the delivery history, marked
// permanent when the same request can't succeed later.
func resendError(resp *http.Response, reply []byte) error {
	var e struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	detail := string(reply)
	if json.Unmarshal(reply, &e) == nil && e.Message != "" {
		detail = e.Message
		if e.Name != "" {
			detail = e.Name + ": " + detail
		}
	}
	err := fmt.Errorf("Resend answered %s: %s", resp.Status, oneLine(detail, 300)) //nolint:staticcheck // ST1005: a product name
	switch {
	case e.Name == "monthly_quota_exceeded":
		return permanent(err)
	case e.Name == "concurrent_idempotent_requests", e.Name == "resource_locked",
		resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode == http.StatusTooManyRequests:
		return err
	case resp.StatusCode < 500:
		return permanent(err)
	}
	return err
}
