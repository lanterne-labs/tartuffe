package twitter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"digital-mirror/backend/categorizer"
	"digital-mirror/backend/core"
	"digital-mirror/backend/llm"
	"digital-mirror/backend/plugins"
	"digital-mirror/backend/search"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCollectHandlesStopsOnUnavailableLLM: an unreachable LLM stops the
// handle loop (no further tweet fetch) and is returned; any other failure is
// recorded and the loop goes on.
func TestCollectHandlesStopsOnUnavailableLLM(t *testing.T) {
	handles := []Handle{{Handle: "a", PersonID: 1}, {Handle: "b", PersonID: 2}, {Handle: "c", PersonID: 3}, {Handle: "d", PersonID: 4}}
	targets := []int64{1, 2, 3, 4, 5}
	var called []string
	stats, err := collectHandles(context.Background(), handles, targets, func(_ context.Context, h Handle) (*Result, error) {
		called = append(called, h.Handle)
		switch h.Handle {
		case "a":
			return nil, errors.New("fetch quota")
		case "c":
			return nil, fmt.Errorf("extracting: %w", llm.ErrUnavailable)
		}
		return &Result{}, nil
	})
	require.ErrorIs(t, err, llm.ErrUnavailable)
	assert.ErrorContains(t, err, "fetch quota")
	assert.Equal(t, []string{"a", "b", "c"}, called, "no handle after the outage")
	assert.Equal(t, 1, stats.Targets)
	assert.Equal(t, []int64{1, 2, 5}, stats.Done, "done: the failed and the collected handles' persons, and the target without a handle")

	called = nil
	_, err = collectHandles(context.Background(), handles[:2], targets, func(_ context.Context, h Handle) (*Result, error) {
		called = append(called, h.Handle)
		return nil, errors.New("fetch quota")
	})
	require.Error(t, err)
	assert.NotErrorIs(t, err, llm.ErrUnavailable)
	assert.Equal(t, []string{"a", "b"}, called)
}

// TestCollectHandlesStopsOnExhaustedCredits: the API's credits ran out, so
// the handle loop stops and the error keeps its marker: the worker lets the
// task wait instead of counting a failed attempt.
func TestCollectHandlesStopsOnExhaustedCredits(t *testing.T) {
	handles := []Handle{{Handle: "a", PersonID: 1}, {Handle: "b", PersonID: 2}, {Handle: "c", PersonID: 3}}
	var called []string
	stats, err := collectHandles(context.Background(), handles, []int64{1, 2, 3}, func(_ context.Context, h Handle) (*Result, error) {
		called = append(called, h.Handle)
		if h.Handle == "b" {
			return nil, fmt.Errorf("window 1/3: %w", search.ErrQuota)
		}
		return &Result{}, nil
	})
	require.ErrorIs(t, err, search.ErrQuota)
	assert.Equal(t, []string{"a", "b"}, called, "no handle after the credits ran out")
	assert.Equal(t, []int64{1}, stats.Done, "the handle refused for the credits is not done")
}

// roundTrip answers every request of an http.Client.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestFetchTweetsMarksExhaustedCredits: a 402 of twitterapi.io is the quota
// marker; another status is a plain failure.
func TestFetchTweetsMarksExhaustedCredits(t *testing.T) {
	status := http.StatusPaymentRequired
	f := &TwitterAPIIOFetcher{apiKey: "k", client: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(status)
		_, _ = rec.WriteString(`{"error":"Unauthorized","message":"Credits is not enough. Please recharge"}`)
		return rec.Result(), nil
	})}}
	_, err := f.FetchTweets(context.Background(), "from:jeanfenetre", FetchOptions{})
	require.ErrorIs(t, err, search.ErrQuota)

	status = http.StatusServiceUnavailable
	_, err = f.FetchTweets(context.Background(), "from:jeanfenetre", FetchOptions{})
	require.ErrorIs(t, err, search.ErrUnavailable, "a 503 after the retries is an outage: the task waits")
	assert.NotErrorIs(t, err, search.ErrQuota)

	status = http.StatusBadRequest
	_, err = f.FetchTweets(context.Background(), "from:jeanfenetre", FetchOptions{})
	require.Error(t, err)
	assert.False(t, search.Waits(err), "a 400 is a plain failure")
}

// TestFetchTweetsRetriesAServerError: twitterapi.io answers 503 « retry in a
// few seconds » (2026-12-06: three such answers failed tasks for good); the
// page is asked again and the tweets come.
func TestFetchTweetsRetriesAServerError(t *testing.T) {
	calls := 0
	f := &TwitterAPIIOFetcher{apiKey: "k", retryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		client: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			calls++
			rec := httptest.NewRecorder()
			if calls <= 2 {
				rec.WriteHeader(http.StatusServiceUnavailable)
				_, _ = rec.WriteString(`{"detail":"This search couldn't be completed right now. Please retry in a few seconds. You were not charged."}`)
				return rec.Result(), nil
			}
			_, _ = rec.WriteString(`{"tweets":[{"id":"1","text":"bonjour","createdAt":"Mon Dec 01 10:00:00 +0000 2026"}],"has_next_page":false}`)
			return rec.Result(), nil
		})}}
	tweets, err := f.FetchTweets(context.Background(), "from:jeanfenetre", FetchOptions{})
	require.NoError(t, err)
	assert.Len(t, tweets, 1)
	assert.Equal(t, 3, calls, "two 503, then the page")
}

// quotaFetcher refuses every fetch for the credits and counts them.
type quotaFetcher struct{ calls int }

func (f *quotaFetcher) FetchTweets(context.Context, string, FetchOptions) ([]Tweet, error) {
	f.calls++
	return nil, fmt.Errorf("failed to fetch tweets page: %w", search.ErrQuota)
}

// TestWindowedCollectionStopsOnExhaustedCredits: a window the API refuses for
// its credits stops the windowed collection (the next windows would be
// refused too) and the error keeps its marker.
func TestWindowedCollectionStopsOnExhaustedCredits(t *testing.T) {
	storer := setupTestDB(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, "TRUNCATE TABLE source_documents RESTART IDENTITY CASCADE")
	require.NoError(t, err)
	store := NewStore(storer)
	personID, err := storer.FindOrInsertPersonWithType(ctx, "jean fenetre", "human")
	require.NoError(t, err)
	require.NoError(t, store.AddHandle(ctx, personID, "jeanfenetre"))
	handles, err := store.GetHandlesByPersonID(ctx, personID)
	require.NoError(t, err)

	fetcher := &quotaFetcher{}
	p := &Provider{Fetcher: fetcher, Storer: storer, Store: store}
	from, to := time.Now().AddDate(0, 0, -9), time.Now()
	_, err = p.CollectFactsWithDateWindows(ctx, handles[0], Options{DateFrom: &from, DateTo: &to, WindowDays: 3, Force: true})
	require.ErrorIs(t, err, search.ErrQuota)
	assert.Equal(t, 1, fetcher.calls, "only the first window is asked")
}

// TestCollectHandlesStopsAtDeadline: an expired context fetches no handle; a
// handle cut by the cancellation is not a failure, its person is not done,
// and no handle starts after it.
func TestCollectHandlesStopsAtDeadline(t *testing.T) {
	handles := []Handle{{Handle: "a", PersonID: 1}, {Handle: "b", PersonID: 2}, {Handle: "c", PersonID: 3}}
	targets := []int64{1, 2, 3}
	var called []string
	collect := func(cut func()) func(context.Context, Handle) (*Result, error) {
		return func(ctx context.Context, h Handle) (*Result, error) {
			called = append(called, h.Handle)
			if h.Handle == "b" {
				cut()
				return nil, fmt.Errorf("fetching: %w", ctx.Err())
			}
			return &Result{}, nil
		}
	}

	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	stats, err := collectHandles(expired, handles, targets, collect(func() {}))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, called, "no handle starts after the deadline")
	assert.Empty(t, stats.Done)

	ctx, cut := context.WithCancel(context.Background())
	defer cut()
	stats, err = collectHandles(ctx, handles, targets, collect(cut))
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"a", "b"}, called, "no handle after the cut")
	assert.Equal(t, []int64{1}, stats.Done, "the cut handle's person is not done")
	assert.Empty(t, stats.Details, "the cut handle is not a failure")
}

// windowFetcher returns one new tweet per fetch and records the start of
// each fetched window.
type windowFetcher struct {
	mu    sync.Mutex
	froms map[time.Time]bool
}

func (f *windowFetcher) FetchTweets(_ context.Context, _ string, opts FetchOptions) ([]Tweet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.froms[*opts.DateFrom] = true
	id := fmt.Sprint(opts.DateFrom.UnixNano())
	return []Tweet{{ID: id, Text: "Nous baisserons la TVA", URL: "https://x.com/jeanfenetre/status/" + id, CreatedAt: opts.DateFrom}}, nil
}

// TestWindowedCollectionStopsOnUnavailableLLM: a window whose extraction hits
// an unreachable LLM stops the windowed collection instead of fetching the
// next windows' tweets (API credits).
func TestWindowedCollectionStopsOnUnavailableLLM(t *testing.T) {
	storer := setupTestDB(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, "TRUNCATE TABLE source_documents RESTART IDENTITY CASCADE")
	require.NoError(t, err)
	store := NewStore(storer)
	personID, err := storer.FindOrInsertPersonWithType(ctx, "jean fenetre", "human")
	require.NoError(t, err)
	require.NoError(t, store.AddHandle(ctx, personID, "jeanfenetre"))
	handles, err := store.GetHandlesByPersonID(ctx, personID)
	require.NoError(t, err)

	_, emb := stubLLM(t, noFactReply, http.StatusOK, `{}`)
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":{"message":"Insufficient credits"}}`)
	}))
	t.Cleanup(fallback.Close)
	t.Setenv("FALLBACK_URL", fallback.URL)
	t.Setenv("FALLBACK_KEY", "fb")
	t.Setenv("FALLBACK_CHAT_MODEL", "fm")
	ext, err := categorizer.NewOpenAIExtractorFromEnv()
	require.NoError(t, err)
	llm.MarkPrimaryDown("test")

	fetcher := &windowFetcher{froms: map[time.Time]bool{}}
	p := &Provider{Fetcher: fetcher, FactExtractor: ext, Embedder: emb, Storer: storer, Store: store}
	from, to := time.Now().AddDate(0, 0, -9), time.Now()
	_, err = p.CollectFactsWithDateWindows(ctx, handles[0], Options{DateFrom: &from, DateTo: &to, WindowDays: 3})
	require.ErrorIs(t, err, llm.ErrUnavailable)
	assert.Len(t, fetcher.froms, 1, "only the first window is fetched")
}

// TestWindowedCollectionExtractsLeftoversOnce: when no window brings a new
// tweet, the person's unfinished tweets are extracted once for the
// collection, not once per window (a failing tweet would use up its attempts
// in one run).
func TestWindowedCollectionExtractsLeftoversOnce(t *testing.T) {
	storer := setupTestDB(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, "TRUNCATE TABLE source_documents RESTART IDENTITY CASCADE")
	require.NoError(t, err)
	store := NewStore(storer)
	personID, err := storer.FindOrInsertPersonWithType(ctx, "jean leftover", "human")
	require.NoError(t, err)
	require.NoError(t, store.AddHandle(ctx, personID, "jeanleftover"))
	handles, err := store.GetHandlesByPersonID(ctx, personID)
	require.NoError(t, err)
	url := "https://x.com/jeanleftover/status/1"
	_, err = storer.SaveFetchedDocuments(ctx, []core.SourceDocument{{
		SourceType: "twitter", URL: url, PersonID: personID, Content: "Bonjour à tous",
	}})
	require.NoError(t, err)

	_, emb := stubLLM(t, noFactReply, http.StatusOK, `{}`)
	t.Setenv("OPEN_AI_API", stubServer(t, http.StatusBadRequest, `{"error":{"message":"bad request"}}`).URL)
	ext, err := categorizer.NewOpenAIExtractorFromEnv()
	require.NoError(t, err)

	p := &Provider{Fetcher: emptyFetcher{}, FactExtractor: ext, Embedder: emb, Storer: storer, Store: store}
	from, to := time.Now().AddDate(0, 0, -9), time.Now()
	_, err = p.CollectFactsWithDateWindows(ctx, handles[0], Options{DateFrom: &from, DateTo: &to, WindowDays: 3})
	require.Error(t, err, "the leftover's extraction fails")
	assert.NotErrorIs(t, err, llm.ErrUnavailable)

	var attempts int
	require.NoError(t, storer.Pool().QueryRow(ctx, `SELECT attempts FROM source_documents WHERE url = $1`, url).Scan(&attempts))
	assert.Equal(t, 1, attempts)
}

// denseFetcher holds one tweet per hour over its range and answers each
// fetch with the MaxTweets newest tweets before opts.DateTo, as the API does.
type denseFetcher struct {
	tweets []Tweet // newest first
	calls  int
}

func newDenseFetcher(from, to time.Time) *denseFetcher {
	f := &denseFetcher{}
	for at := to.Add(-time.Hour); !at.Before(from); at = at.Add(-time.Hour) {
		at := at
		id := fmt.Sprint(at.Unix())
		f.tweets = append(f.tweets, Tweet{ID: id, Text: "Nous baisserons la TVA " + id, URL: "https://x.com/jeandense/status/" + id, CreatedAt: &at})
	}
	return f
}

func (f *denseFetcher) FetchTweets(_ context.Context, _ string, opts FetchOptions) ([]Tweet, error) {
	f.calls++
	var out []Tweet
	for _, tw := range f.tweets {
		if !tw.CreatedAt.Before(*opts.DateTo) || tw.CreatedAt.Before(*opts.DateFrom) {
			continue
		}
		out = append(out, tw)
		if len(out) == opts.MaxTweets {
			break
		}
	}
	return out, nil
}

// TestCollectFactsFetchesADenseRangeWhole: a range with more tweets than one
// fetch returns is fetched in rounds until every tweet is in, and only then
// logged as fetched. Before, the fetch stopped at the cap and the whole range
// was logged: the older tweets were never fetched.
func TestCollectFactsFetchesADenseRangeWhole(t *testing.T) {
	storer := setupTestDB(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, "TRUNCATE TABLE source_documents RESTART IDENTITY CASCADE")
	require.NoError(t, err)
	store := NewStore(storer)
	personID, err := storer.FindOrInsertPersonWithType(ctx, "jean dense", "human")
	require.NoError(t, err)
	require.NoError(t, store.AddHandle(ctx, personID, "jeandense"))
	handles, err := store.GetHandlesByPersonID(ctx, personID)
	require.NoError(t, err)
	_, emb := stubLLM(t, noFactReply, http.StatusOK, `{}`)
	ext, err := categorizer.NewOpenAIExtractorFromEnv()
	require.NoError(t, err)

	to := time.Now().UTC().Truncate(24 * time.Hour)
	from := to.AddDate(0, 0, -2) // 48 tweets
	fetcher := newDenseFetcher(from, to)
	p := &Provider{Fetcher: fetcher, FactExtractor: ext, Embedder: emb, Storer: storer, Store: store}
	res, err := p.CollectFacts(ctx, handles[0], Options{DateFrom: &from, DateTo: &to, MaxTweets: 10})
	require.NoError(t, err)
	assert.Equal(t, 48, res.TweetsFetched, "every tweet of the range")
	assert.GreaterOrEqual(t, fetcher.calls, 5, "at least 4 full rounds and a last one under the cap")
	fetched, err := store.IsRangeFetched(ctx, handles[0].ID, from, to)
	require.NoError(t, err)
	assert.True(t, fetched, "the whole range is logged once every tweet is in")
}

// TestWithoutHandle: the targets with no active handle are named, so a
// collection task done with nothing fetched says why.
func TestWithoutHandle(t *testing.T) {
	targets := []plugins.Target{{PersonID: 1, Name: "a"}, {PersonID: 2, Name: "b"}, {PersonID: 3, Name: "c"}}
	handles := []Handle{{PersonID: 2, Handle: "bb"}, {PersonID: 9, Handle: "other"}}
	assert.Equal(t, []string{"a: no twitter handle", "c: no twitter handle"}, withoutHandle(targets, handles))
	assert.Nil(t, withoutHandle(targets[1:2], handles))
}
