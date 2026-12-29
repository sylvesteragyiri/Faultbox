// Package tsmon monitors Typesense search servers through their own
// statistics. It never reads collections or searches, and it refuses API keys
// that could.
package tsmon

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
)

const (
	maxURLLen = 2048
	maxKeyLen = 512
)

// Login is what a check connects with. The two are entered separately and
// sealed together: a key in a URL would end up in logs.
type Login struct {
	URL string `json:"url"` // scheme and host
	Key string `json:"key"`
}

// NewLogin checks an address and an API key, without connecting.
func NewLogin(address, key string) (Login, error) {
	address, key = strings.TrimSpace(address), strings.TrimSpace(key)
	if len(address) > maxURLLen {
		return Login{}, Problem("The address must be at most 2048 bytes.")
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return Login{}, Problem("Enter an address such as http://typesense:8108, without a path or key.")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return Login{}, Problem("The port in the address must be between 1 and 65535.")
		}
	}
	if key == "" {
		return Login{}, Problem("Enter the API key.")
	}
	if len(key) > maxKeyLen || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return Login{}, Problem("That can't be a Typesense API key. Copy only the key itself.")
	}
	return Login{URL: u.Scheme + "://" + u.Host, Key: key}, nil
}

// Seal encrypts the login for storing.
func (l Login) Seal(key []byte) ([]byte, error) {
	b, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return auth.Seal(key, b)
}

// OpenLogin decrypts a stored login.
func OpenLogin(key, sealed []byte) (Login, error) {
	var l Login
	plain, err := auth.Unseal(key, sealed)
	if err != nil || json.Unmarshal(plain, &l) != nil {
		return Login{}, errUndecrypted
	}
	return l, nil
}
