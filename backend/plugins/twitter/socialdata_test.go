package twitter

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"digital-mirror/backend/search"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testAPI is a client of a test server, without waits.
func testAPI(t *testing.T, name string, h http.HandlerFunc) apiClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return apiClient{name: name, apiKey: "k", client: srv.Client(), baseURL: srv.URL}
}

func day(d int) *time.Time {
	at := time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC)
	return &at
}

// TestSocialDataReadsPastAMissingCursor: the search follows the cursors, goes
// on below the oldest tweet when X gives none, and ends on an empty page.
func TestSocialDataReadsPastAMissingCursor(t *testing.T) {
	var asked []string
	s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/twitter/search", r.URL.Path)
		assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		q := r.URL.Query()
		asked = append(asked, q.Get("query")+"|"+q.Get("cursor"))
		switch len(asked) {
		case 1:
			_, _ = io.WriteString(w, `{"next_cursor":"c1","tweets":[{"id_str":"2003","tweet_created_at":"2026-12-26T10:00:00.000000Z","text":null,"full_text":"Nous voterons contre.","lang":"fr","user":{"screen_name":"jeanfenetre","name":"Jean Fenêtre"},"in_reply_to_status_id_str":"9","retweeted_status":null,"views_count":70,"favorite_count":7}]}`)
		case 2:
			_, _ = io.WriteString(w, `{"next_cursor":null,"tweets":[{"id_str":"2002","tweet_created_at":"2026-12-25T10:00:00.000000Z","full_text":"RT","user":{"screen_name":"jeanfenetre"},"retweeted_status":{"id_str":"1"}},{"id_str":"2001","tweet_created_at":"2026-12-20T10:00:00.000000Z","full_text":"before the range","user":{"screen_name":"jeanfenetre"}}]}`)
		default:
			_, _ = io.WriteString(w, `{"next_cursor":null,"tweets":[]}`)
		}
	})}
	tweets, err := s.FetchTweets(context.Background(), "from:jeanfenetre", FetchOptions{DateFrom: day(24), DateTo: day(27)})
	require.NoError(t, err)

	full := fmt.Sprintf("from:jeanfenetre since_time:%d until_time:%d", day(24).Unix(), day(27).Unix())
	assert.Equal(t, []string{full + "|", full + "|c1", full + " max_id:2000|"}, asked)
	require.Len(t, tweets, 2, "the tweet out of the range is left out")
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	assert.Equal(t, Tweet{ID: "2003", Text: "Nous voterons contre.", AuthorHandle: "jeanfenetre", AuthorName: "Jean Fenêtre",
		URL: "https://x.com/jeanfenetre/status/2003", Lang: "fr", CreatedAt: &at, IsReply: true, Views: 70, Likes: 7}, tweets[0])
	assert.True(t, tweets[1].IsRetweet)
}

// TestSearchFailsOnAFailedPage: tweets read before a page that fails are not
// given as the whole range.
func TestSearchFailsOnAFailedPage(t *testing.T) {
	calls := 0
	s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls > 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"next_cursor":"c1","tweets":[{"id_str":"5","full_text":"a"}]}`)
	})}
	tweets, err := s.FetchTweets(context.Background(), "from:x", FetchOptions{})
	require.ErrorIs(t, err, search.ErrUnavailable)
	assert.Empty(t, tweets)
}

// TestRefusalsWait: a service that closed or refuses the key is not tried
// again at once, and the task waits instead of failing.
func TestRefusalsWait(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusGone} {
		calls := 0
		s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.WriteHeader(status)
		})}
		s.api.retryDelays = []time.Duration{time.Millisecond}
		_, err := s.FetchTweets(context.Background(), "from:x", FetchOptions{})
		require.ErrorIs(t, err, search.ErrUnavailable, "status %d", status)
		assert.Equal(t, 1, calls, "status %d", status)
	}
}

// TestSearchStopsOutOfTheRange: a service that ignores the dates is not paid
// for the whole timeline, with a cursor, without one, or with ids that are not
// numbers.
func TestSearchStopsOutOfTheRange(t *testing.T) {
	for name, c := range map[string]struct{ id, next string }{
		"cursor": {"%d", `"c"`}, "max_id": {"%d", "null"}, "ids that are not numbers": {"x%d", `"c"`},
	} {
		t.Run(name, func(t *testing.T) {
			n := 1 << 30
			s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, _ *http.Request) {
				n--
				_, _ = fmt.Fprintf(w, `{"next_cursor":%s,"tweets":[{"id_str":"`+c.id+`","tweet_created_at":"2020-01-01T10:00:00.000000Z","full_text":"old"}]}`, c.next, n)
			})}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, err := s.FetchTweets(ctx, "from:x", FetchOptions{DateFrom: day(24), DateTo: day(25)})
			var re *RangeError
			require.ErrorAs(t, err, &re)
			assert.Equal(t, maxStrays+1, 1<<30-n, "one request for each stray tweet")
		})
	}
}

// TestAnswerWithoutTweets: a 200 that holds no list, or a tweet without its
// id, is not an empty range.
func TestAnswerWithoutTweets(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"tweets":null}`, `{"status":"error","message":"busy"}`, `{"tweets":[{"full_text":"a"}]}`} {
		s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })}
		_, err := s.FetchTweets(context.Background(), "from:x", FetchOptions{})
		var ae *AnswerError
		require.ErrorAs(t, err, &ae, body)
	}
}

// TestOutageLine: the digest speaks after three hours without a served search,
// whatever the cause, and stops at the first one that is served.
func TestOutageLine(t *testing.T) {
	t.Cleanup(func() { noteSearch(nil, time.Time{}) })
	noteSearch(nil, *day(24))
	assert.Empty(t, OutageLine(*day(25)))
	noteSearch(fmt.Errorf("page: %w", search.ErrUnavailable), *day(24))
	noteSearch(fmt.Errorf("page: %w", search.ErrUnavailable), day(24).Add(9*time.Hour))
	assert.Empty(t, OutageLine(day(24).Add(2*time.Hour)))
	assert.Equal(t, "la source de tweets SocialData ne répond plus depuis 24 h", OutageLine(*day(25)))
	noteSearch(nil, *day(25))
	assert.Empty(t, OutageLine(*day(26)))
}

// TestOutageOfTheSecondPage: a first page that answers does not hide that no
// search ends, and a search that we stop is not an outage.
func TestOutageOfTheSecondPage(t *testing.T) {
	t.Cleanup(func() { noteSearch(nil, time.Time{}) })
	noteSearch(nil, time.Now())
	s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") != "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"next_cursor":"c1","tweets":[{"id_str":"5","full_text":"a"}]}`)
	})}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.FetchTweets(stopped, "from:x", FetchOptions{})
	require.Error(t, err)
	assert.Empty(t, OutageLine(time.Now().Add(4*time.Hour)))

	noteSearch(search.ErrUnavailable, time.Now().Add(-4*time.Hour))
	_, err = s.FetchTweets(context.Background(), "from:x", FetchOptions{})
	require.ErrorIs(t, err, search.ErrUnavailable)
	assert.NotEmpty(t, OutageLine(time.Now()), "the first page did not clear the outage")
}

// TestUserInfo: a profile is read, a missing one is nil, and an answer without
// a profile confirms nothing.
func TestUserInfo(t *testing.T) {
	status, body := http.StatusOK, `{"screen_name":"x","name":"X","description":"Député","verified":true,"followers_count":7}`
	s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})}
	info, err := s.userInfo(context.Background(), "x")
	require.NoError(t, err)
	assert.Equal(t, &userInfo{Name: "X", Description: "Député", IsVerified: true, Followers: 7}, info)

	body = `{"status":"error","message":"busy"}`
	info, err = s.userInfo(context.Background(), "x")
	var ae *AnswerError
	require.ErrorAs(t, err, &ae)
	assert.Nil(t, info)

	status = http.StatusNotFound
	info, err = s.userInfo(context.Background(), "x")
	require.NoError(t, err)
	assert.Nil(t, info)
}

// TestNoRedirect: the key does not follow a redirect.
func TestNoRedirect(t *testing.T) {
	followed := false
	c := testAPI(t, "SocialData", func(w http.ResponseWriter, r *http.Request) {
		if followed = r.URL.Path == "/other"; !followed {
			http.Redirect(w, r, "/other", http.StatusFound)
		}
	})
	c.client.CheckRedirect = newAPIClient("SocialData", "k", "").client.CheckRedirect
	_, err := (&SocialData{api: c}).FetchTweets(context.Background(), "from:x", FetchOptions{})
	require.Error(t, err)
	assert.False(t, followed)
}

// TestLookup: the ids go in one call, and a missing tweet is only absent.
func TestLookup(t *testing.T) {
	s := &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.JSONEq(t, `{"ids":[11,1924473372236476749]}`, string(body))
		_, _ = io.WriteString(w, `{"tweets":[{"id_str":"11","full_text":"t"}]}`)
	})}
	tweets, err := s.FetchTweetsByIDs(context.Background(), []string{"11", "1924473372236476749"})
	require.NoError(t, err)
	require.Len(t, tweets, 1)
	assert.Equal(t, "11", tweets[0].ID)
}

// TestSocialData_Integration reads real tweets when the key is set.
func TestSocialData_Integration(t *testing.T) {
	s, err := NewSocialDataFromEnv()
	if err != nil {
		t.Skip("SOCIALDATA_API_KEY not set, skipping integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	from := time.Now().AddDate(0, 0, -14)
	tweets, err := s.FetchTweets(ctx, "from:MLP_officiel", FetchOptions{MaxTweets: 25, DateFrom: &from})
	require.NoError(t, err)
	require.NotEmpty(t, tweets)
	for _, tw := range tweets {
		assert.NotEmpty(t, tw.Text)
		assert.NotNil(t, tw.CreatedAt)
		assert.Contains(t, tw.URL, "/status/"+tw.ID)
	}
}
