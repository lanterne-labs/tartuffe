package search

import (
	"errors"
	"net/http"
	"strings"
)

// ErrQuota marks a search the provider refused for its quota or its rate
// (Serper "Not enough credits", Brave's open circuit, SerpAPI 429; the tweet
// search of twitterapi.io answers 402 when its credits ran out). The search
// was not made: the caller waits for the quota instead of taking the period
// as searched or failed.
var ErrQuota = errors.New("search quota exhausted")

// ErrUnavailable marks a search the provider could not serve for a while: it
// answered a server error (5xx) again after the client's own retries
// (twitterapi.io, 2026-12-06: « This search couldn't be completed right now.
// Please retry in a few seconds »; three such answers failed a task for good).
// The search was not made: the caller waits a short time, without counting it
// as a failure of the task.
var ErrUnavailable = errors.New("search provider unavailable")

// Waits reports whether a search error means the provider did not serve
// (ErrQuota or ErrUnavailable): the task waits instead of failing.
func Waits(err error) bool {
	return errors.Is(err, ErrQuota) || errors.Is(err, ErrUnavailable)
}

// quotaStatus reports whether an HTTP status is a provider's quota answer.
func quotaStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusPaymentRequired
}

// quotaMessage reports whether a provider's error text names its quota.
func quotaMessage(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "not enough credits") || strings.Contains(m, "run out of searches") ||
		strings.Contains(m, "quota") || strings.Contains(m, "rate limit")
}
