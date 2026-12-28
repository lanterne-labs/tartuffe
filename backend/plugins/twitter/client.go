package twitter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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
)

// searchRetryDelays are the waits before each new try of a request the
// service answered with a server error or a 429.
var searchRetryDelays = []time.Duration{3 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

// errNotFound is a 404 of a service.
var errNotFound = errors.New("not found")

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
	return apiClient{name: name, apiKey: apiKey, client: &http.Client{Timeout: httpTimeout}, baseURL: baseURL,
		pageDelay: defaultPageDelay, retryDelays: searchRetryDelays}
}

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
	status := fmt.Sprintf("%s returned status %d: %.300s", c.name, resp.StatusCode, answer)
	switch code := resp.StatusCode; {
	case code == http.StatusOK:
		if err := json.Unmarshal(answer, out); err != nil {
			return false, fmt.Errorf("%s: failed to decode the answer: %w", c.name, err)
		}
		return false, nil
	case code == http.StatusPaymentRequired:
		return false, fmt.Errorf("%w: %s", search.ErrQuota, status)
	case code >= 500 || code == http.StatusTooManyRequests:
		return true, fmt.Errorf("%w: %s", search.ErrUnavailable, status)
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusGone:
		return false, fmt.Errorf("%w: %s", search.ErrUnavailable, status)
	case code == http.StatusNotFound:
		return false, fmt.Errorf("%w: %s", errNotFound, status)
	default:
		return false, errors.New(status)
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
// fails the search: the caller takes a short list for the whole range.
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
	asked, cursor, oldest := full, "", uint64(0)
	for len(all) < limit {
		p, err := page(ctx, asked, cursor)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch tweets page: %w", err)
		}
		fresh := 0
		for _, tw := range p.tweets {
			if tw.ID == "" || seen[tw.ID] {
				continue
			}
			seen[tw.ID] = true
			fresh++
			if id := tweetNumber(tw.ID); id > 0 && (oldest == 0 || id < oldest) {
				oldest = id
			}
			if inRange(tw, opts) && len(all) < limit {
				all = append(all, tw)
			}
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
