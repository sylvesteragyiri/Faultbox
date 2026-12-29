package netguard

import (
	"errors"
	"testing"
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
		if err := CheckAddress("tcp", address, nil); errors.Is(err, ErrBlockedAddress) != blocked {
			t.Errorf("CheckAddress(%s) = %v, want blocked %t", address, err, blocked)
		}
	}
}
