package unit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/qr"
)

// The hashes are of the same codes made by the Python "qrcode" library.
func TestQRCodesMatchAnotherEncoder(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		text string
		size int
		hash string
	}{
		{"otpauth://totp/Faultbox:a@example.com?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Faultbox", 41, "2640e24bc943c651b3deedb2a5ca8e5c42716855be811bfff4683c81c639dcc9"},
		// Version 9: version information and blocks of two lengths.
		{strings.Repeat("a", 180), 53, "51e9eeb42b7c34fe3c4a1eca8c54acc356cac5bee66d33edcda6bdf92e283c03"},
	} {
		c, err := qr.Encode(tt.text)
		if err != nil {
			t.Fatal(err)
		}
		var modules strings.Builder
		for y := range c.Size {
			for x := range c.Size {
				if c.Dark(x, y) {
					modules.WriteByte('1')
				} else {
					modules.WriteByte('0')
				}
			}
		}
		sum := sha256.Sum256([]byte(modules.String()))
		if got := hex.EncodeToString(sum[:]); c.Size != tt.size || got != tt.hash {
			t.Errorf("%d bytes: size %d, hash %s", len(tt.text), c.Size, got)
		}
	}
}

func TestQRCodeSizes(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]int{0: 21, 14: 21, 15: 25, 180: 53, 181: 57, 666: 97} {
		c, err := qr.Encode(strings.Repeat("a", n))
		if err != nil || c.Size != want {
			t.Fatalf("%d bytes: %+v, %v; want size %d", n, c, err, want)
		}
		if c.ViewSize() != want+8 || !strings.HasPrefix(c.Path(), "M4,4h7v1h-7z") {
			t.Errorf("%d bytes: view %d, path %.20s", n, c.ViewSize(), c.Path())
		}
	}
	if _, err := qr.Encode(strings.Repeat("a", 667)); !errors.Is(err, qr.ErrTooLong) {
		t.Errorf("667 bytes: %v, want ErrTooLong", err)
	}
}
