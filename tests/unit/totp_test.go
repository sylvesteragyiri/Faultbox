package unit

import (
	"bytes"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
)

// The SHA-1 vectors of RFC 6238, appendix B, cut to 6 digits.
func TestTOTPMatchesTheRFC(t *testing.T) {
	t.Parallel()
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		if got := auth.TOTPCode(secret, time.Unix(unix, 0)); got != want {
			t.Errorf("at %d: %s, want %s", unix, got, want)
		}
	}
}

func TestCheckTOTPAllowsOneStepOfDrift(t *testing.T) {
	t.Parallel()
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	for offset, want := range map[time.Duration]bool{-30 * time.Second: true, 0: true, 30 * time.Second: true, -90 * time.Second: false, 90 * time.Second: false} {
		step, ok := auth.CheckTOTP(secret, auth.TOTPCode(secret, now.Add(offset)), now)
		if ok != want {
			t.Errorf("offset %s: ok = %t", offset, ok)
		}
		if ok && step != now.Add(offset).Unix()/30 {
			t.Errorf("offset %s: step %d", offset, step)
		}
	}
	for _, bad := range []string{"", "12345", "abcdef"} {
		if _, ok := auth.CheckTOTP(secret, bad, now); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	t.Parallel()
	codes, hashes, err := auth.NewRecoveryCodes()
	if err != nil || len(codes) != 10 || len(hashes) != 10 {
		t.Fatalf("%d codes, %d hashes, %v", len(codes), len(hashes), err)
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if seen[c] || auth.IsTOTPCode(auth.NormalizeCode(c)) {
			t.Errorf("bad code %q", c)
		}
		seen[c] = true
		typed := " " + string(bytes.ToUpper([]byte(c))) + " "
		if !bytes.Equal(auth.HashRecoveryCode(typed), hashes[i]) {
			t.Errorf("%q doesn't match its hash however it is typed", c)
		}
	}
	if !auth.IsTOTPCode(auth.NormalizeCode("123 456")) {
		t.Error("a code typed with a space isn't recognised")
	}
}
