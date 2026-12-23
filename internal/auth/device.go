package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"strings"
)

// A device token marks a browser that has logged in as an email before. Its
// login failures are counted apart from everyone else's, so a stranger who
// keeps failing against an email can't lock its owner out. It is not a
// credential: the password is still required.

// NewDeviceToken returns a token for a browser that just logged in as email.
func NewDeviceToken(key []byte, email string) (string, error) {
	id, _, err := NewToken()
	if err != nil {
		return "", err
	}
	return id + "." + deviceMAC(key, id, email), nil
}

// DeviceID returns the random ID in a token issued for email, or false if the
// token is missing, forged or for another email.
func DeviceID(key []byte, token, email string) (string, bool) {
	id, mac, ok := strings.Cut(token, ".")
	if !ok || id == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(mac), []byte(deviceMAC(key, id, email))) != 1 {
		return "", false
	}
	return id, true
}

func deviceMAC(key []byte, id, email string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(id + "." + strings.ToLower(strings.TrimSpace(email))))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
