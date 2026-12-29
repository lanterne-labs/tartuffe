package twitter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"digital-mirror/backend/search"

	"github.com/rs/zerolog/log"
)

const (
	httpTimeout = 30 * time.Second
	// defaultPageDelay is the wait before each request: SocialData allows 120
	// requests per minute.
	defaultPageDelay = 500 * time.Millisecond
	// maxAnswerBytes bounds an answer read in memory.
	maxAnswerBytes = 16 << 20
	// maxStrays is how many tweets out of the asked range a search accepts: each
	// one is paid for, and more mean that the service ignores the range.
	maxStrays = 20
	// outageAfter is the outage the digest speaks of; a shorter one passes alone.
	outageAfter = 3 * time.Hour
)

// searchRetryDelays are the waits before each new try of a request the
// service answered with a server error or a 429.
var searchRetryDelays = []time.Duration{3 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

// errNotFound is a 404 of a service.
var errNotFound = errors.New("not found")

// RangeError is a search whose answers are not in the asked range. The search
// stops there: it would read, and pay for, the whole timeline of the account.
type RangeError struct {
	Service string
	Strays  int // tweets read out of the range
}

func (e *RangeError) Error() string {
	return fmt.Sprintf("%s ignores the dates of the search: %d tweets out of the range", e.Service, e.Strays)
}

// AnswerError is an answer that is served (200) without what was asked: it
// says nothing about the range, which must not be recorded as read.
type AnswerError struct{ Service, Missing string }

func (e *AnswerError) Error() string {
	return fmt.Sprintf("%s: answer without %s", e.Service, e.Missing)
}

// StatusError is an answer with another status than 200: the service refused
// the request, and so did not sell it.
type StatusError struct {
	Service string
	Status  int
	Answer  string // the start of the answer
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s returned status %d: %s", e.Service, e.Status, e.Answer)
}

// outage is when the service stopped serving our searches; zero while it
// serves them. Every client of the process writes it, and the digest reads it.
var outage struct {
	sync.Mutex
	since time.Time
}

func noteSearch(err error, now time.Time) {
	outage.Lock()
	defer outage.Unlock()
	switch {
	case err == nil:
		outage.since = time.Time{}
	case errors.Is(err, search.ErrUnavailable) && outage.since.IsZero():
		outage.since = now
	}
}

// OutageLine is the line of the daily digest when no search was served for
// outageAfter: the tasks wait without failing, so nothing else says it.
func OutageLine(now time.Time) string {
	outage.Lock()
	defer outage.Unlock()
	if outage.since.IsZero() || now.Sub(outage.since) < outageAfter {
		return ""
	}
	return fmt.Sprintf("la source de tweets SocialData ne répond plus depuis %d h", int(now.Sub(outage.since).Hours()))
}

// apiClient makes the requests to the service.
type apiClient struct {
	name   string
	apiKey string
	client *http.Client
	// baseURL is the address of the API (a test server in tests).
	baseURL string
	// pageDelay is the wait before each request.
	pageDelay time.Duration
	// retryDelays are the waits between the tries of a request.
	retryDelays []time.Duration
}

func newAPIClient(name, apiKey, baseURL string) apiClient {
	return apiClient{name: name, apiKey: apiKey, client: &http.Client{Timeout: httpTimeout, CheckRedirect: noRedirect}, baseURL: baseURL,
		pageDelay: defaultPageDelay, retryDelays: searchRetryDelays}
}

// noRedirect keeps the key on the address it is meant for.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// call makes a request and decodes its JSON answer into out. A server error,
// a 429 or a lost connection is tried again after each of the retry delays.
func (c *apiClient) call(ctx context.Context, method, path string, body []byte, out any) error {
	if err := sleep(ctx, c.pageDelay); err != nil {
		return err
	}
	for try := 0; ; try++ {
		again, err := c.callOnce(ctx, method, path, body, out)
		if err == nil || !again || ctx.Err() != nil || try >= len(c.retryDelays) {
			return err
		}
		log.Warn().Err(err).Int("try", try+1).Dur("wait", c.retryDelays[try]).Msg("twitter: request not served; trying again")
		if err := sleep(ctx, c.retryDelays[try]); err != nil {
			return err
		}
	}
}

// callOnce makes one request. again says that the same request may be served
// a little later. The error wraps search.ErrQuota when the credit ran out,
// and search.ErrUnavailable when the service does not serve us at all (down,
// closed, or the key refused): in both cases the task waits.
func (c *apiClient) callOnce(ctx context.Context, method, path string, body []byte, out any) (again bool, err error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, strings.NewReader(string(body)))
	if err != nil {
		return false, fmt.Errorf("%s: failed to create request: %w", c.name, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return true, fmt.Errorf("%w: %s: request failed: %w", search.ErrUnavailable, c.name, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return true, fmt.Errorf("%w: %s: reading the answer: %w", search.ErrUnavailable, c.name, err)
	}
	status := &StatusError{Service: c.name, Status: resp.StatusCode, Answer: fmt.Sprintf("%.300s", answer)}
	switch code := resp.StatusCode; {
	case code == http.StatusOK:
		if err := json.Unmarshal(answer, out); err != nil {
			return false, fmt.Errorf("%s: failed to decode the answer: %w", c.name, err)
		}
		return false, nil
	case code == http.StatusPaymentRequired:
		return false, fmt.Errorf("%w: %w", search.ErrQuota, status)
	case code >= 500 || code == http.StatusTooManyRequests:
		return true, fmt.Errorf("%w: %w", search.ErrUnavailable, status)
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusGone:
		return false, fmt.Errorf("%w: %w", search.ErrUnavailable, status)
	case code == http.StatusNotFound:
		return false, fmt.Errorf("%w: %w", errNotFound, status)
	default:
		return false, status
	}
}

// sleep waits d, or less when ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// searchPage is one page of a search, newest tweet first.
type searchPage struct {
	tweets []Tweet
	next   string // the cursor of the next page; empty: none was given
}

// searchAll reads the pages of a search until opts.MaxTweets tweets (default
// 50) or the end of the range. X may stop giving cursors before the end of a
// long search, so a search without a cursor goes on below the oldest tweet
// read (max_id) and ends on a page that brings nothing new. A page that fails
// fails the search: the caller takes a short list for the whole range. So do
// more than maxStrays tweets out of the range (*RangeError).
func searchAll(ctx context.Context, name, query string, opts FetchOptions, page func(ctx context.Context, query, cursor string) (searchPage, error)) ([]Tweet, error) {
	limit := opts.MaxTweets
	if limit <= 0 {
		limit = defaultMaxTweets
	}
	full := query
	if opts.DateFrom != nil {
		full += fmt.Sprintf(" since_time:%d", opts.DateFrom.Unix())
	}
	if opts.DateTo != nil {
		full += fmt.Sprintf(" until_time:%d", opts.DateTo.Unix())
	}

	var all []Tweet
	seen := make(map[string]bool)
	asked, cursor, oldest, strays := full, "", uint64(0), 0
	for len(all) < limit {
		p, err := page(ctx, asked, cursor)
		if err != nil {
			// A search that we stopped says nothing about the service.
			if ctx.Err() == nil {
				noteSearch(err, time.Now())
			}
			return nil, fmt.Errorf("failed to fetch tweets page: %w", err)
		}
		fresh := 0
		for _, tw := range p.tweets {
			if seen[tw.ID] {
				continue
			}
			seen[tw.ID] = true
			fresh++
			if id := tweetNumber(tw.ID); id > 0 && (oldest == 0 || id < oldest) {
				oldest = id
			}
			if !inRange(tw, opts) {
				strays++
			} else if len(all) < limit {
				all = append(all, tw)
			}
		}
		if strays > maxStrays {
			return nil, &RangeError{Service: name, Strays: strays}
		}
		if fresh == 0 {
			break
		}
		if cursor = p.next; cursor == "" {
			if oldest == 0 {
				break
			}
			asked = fmt.Sprintf("%s max_id:%d", full, oldest-1)
		}
	}
	// Only a whole search is a served one: when the second pages fail, the
	// first ones still answer.
	noteSearch(nil, time.Now())
	log.Info().Str("source", name).Str("query", full).Int("tweets_fetched", len(all)).Msg("twitter: fetch completed")
	return all, nil
}

// inRange reports whether a tweet is in [DateFrom, DateTo), to the second. An
// undated tweet is kept.
func inRange(tw Tweet, opts FetchOptions) bool {
	if tw.CreatedAt == nil {
		return true
	}
	at := tw.CreatedAt.Unix()
	return (opts.DateFrom == nil || at >= opts.DateFrom.Unix()) && (opts.DateTo == nil || at < opts.DateTo.Unix())
}
