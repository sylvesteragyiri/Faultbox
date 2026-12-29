package tsmon

import (
	"errors"
	"net/http"

	"github.com/sylvesteragyiri/faultbox/internal/netguard"
)

// Problem is why a check failed: a fixed sentence, safe to store, log and
// show. What a server answers could contain anything.
type Problem string

func (p Problem) Error() string { return string(p) }

const (
	errKey          = Problem("Typesense rejected the API key. It may be wrong, expired or deleted, or not allowed to read the statistics.")
	errNotTypesense = Problem("Something answered, but not like Typesense. Check the address and port.")
	errUndecrypted  = Problem("The saved address and API key could not be decrypted. FAULTBOX_SECRET may have changed, so enter them again.")
	errKeyUnknown   = Problem("Faultbox couldn't find out what the API key may do, so it doesn't use it. Try again once the server is healthy, and connect to Typesense itself, not through a filtering proxy.")
	errTooPowerful  = "The API key can do more than monitor, so Faultbox doesn't use it."
)

// RightsError refuses a key that can do more than monitor.
type RightsError struct {
	Findings []string // what it can do, in sentences
}

func (*RightsError) Error() string { return errTooPowerful }

// explain turns any error of a check into a Problem or a *RightsError.
func explain(err error) error {
	var (
		problem Problem
		rights  *RightsError
	)
	switch {
	case errors.As(err, &problem):
		return problem
	case errors.As(err, &rights):
		return rights
	case errors.Is(err, http.ErrSchemeMismatch):
		return Problem("The server doesn't use TLS. On a private network, start the address with http://.")
	}
	if reason := netguard.Explain(err, "Typesense"); reason != "" {
		return Problem(reason)
	}
	return Problem("The Typesense check failed.")
}

// explainStatus says what an answer other than 200 means.
func explainStatus(status int) error {
	switch {
	case status == http.StatusUnauthorized:
		return errKey
	case status == http.StatusForbidden:
		return Problem("The request was refused with status 403. Typesense itself doesn't do that, so check any proxy or firewall in front of it.")
	case status == http.StatusTooManyRequests:
		return Problem("Typesense's rate limits blocked the check.")
	case status >= 300 && status < 400:
		return Problem("The address redirects somewhere else. Enter the address it leads to, for example with https://.")
	case status == http.StatusServiceUnavailable:
		return Problem("Typesense isn't ready.")
	case status >= 500:
		return Problem("Typesense, or a proxy in front of it, returned an error.")
	}
	return errNotTypesense
}
