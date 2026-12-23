package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: authenticator apps only agree on SHA-1 (RFC 6238); HMAC-SHA1 is not affected by collisions
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Two-factor codes follow RFC 6238 with the settings every authenticator app
// supports: SHA-1, 6 digits, 30-second steps.
const (
	totpStep       = 30
	totpSecretSize = 20

	recoveryCodeCount = 10
	recoveryCodeBytes = 10 // 80 bits: a fast hash is safe
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a random two-factor secret.
func NewTOTPSecret() ([]byte, error) {
	secret := make([]byte, totpSecretSize)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("generate two-factor secret: %w", err)
	}
	return secret, nil
}

// TOTPKey is the secret as people type it into an authenticator app.
func TOTPKey(secret []byte) string { return base32NoPad.EncodeToString(secret) }

// TOTPURL is the otpauth:// link that password managers and phones accept.
func TOTPURL(secret []byte, email string) string {
	u := url.URL{Scheme: "otpauth", Host: "totp", Path: "/Faultbox:" + email}
	u.RawQuery = "secret=" + TOTPKey(secret) + "&issuer=Faultbox"
	return u.String()
}

// TOTPCode returns the code for the time step containing t.
func TOTPCode(secret []byte, t time.Time) string { return totpCode(secret, t.Unix()/totpStep) }

func totpCode(secret []byte, step int64) string {
	m := hmac.New(sha1.New, secret)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step)) //nolint:gosec // G115: the bit pattern is what RFC 4226 hashes
	m.Write(msg[:])
	sum := m.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1_000_000)
}

// CheckTOTP returns the time step code belongs to, allowing one step either
// way for clock drift. The caller must refuse a step that was used before.
func CheckTOTP(secret []byte, code string, now time.Time) (step int64, ok bool) {
	current := now.Unix() / totpStep
	for s := current - 1; s <= current+1; s++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, s)), []byte(code)) == 1 {
			step, ok = s, true
		}
	}
	return step, ok
}

// NormalizeCode removes the spaces and dashes people type in codes.
func NormalizeCode(code string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code)))
}

// IsTOTPCode reports whether a normalized code has the shape of an
// authenticator code rather than a recovery code.
func IsTOTPCode(code string) bool {
	return len(code) == 6 && strings.Trim(code, "0123456789") == ""
}

// NewRecoveryCodes returns one-time codes to show once, and their hashes.
func NewRecoveryCodes() (codes []string, hashes [][]byte, err error) {
	for range recoveryCodeCount {
		buf := make([]byte, recoveryCodeBytes)
		if _, err := rand.Read(buf); err != nil {
			return nil, nil, fmt.Errorf("generate recovery code: %w", err)
		}
		c := strings.ToLower(base32NoPad.EncodeToString(buf))
		codes = append(codes, c[:4]+"-"+c[4:8]+"-"+c[8:12]+"-"+c[12:])
		hashes = append(hashes, HashRecoveryCode(c))
	}
	return codes, hashes, nil
}

// HashRecoveryCode hashes a recovery code however it was typed.
func HashRecoveryCode(code string) []byte {
	sum := sha256.Sum256([]byte(NormalizeCode(code)))
	return sum[:]
}
