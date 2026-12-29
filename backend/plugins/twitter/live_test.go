package twitter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"digital-mirror/backend/search"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// realAccounts are the candidates of 2026-12-29 as the database spells them.
var realAccounts = map[string]string{
	"jean-luc melenchon": "jlmelenchon", "marine le pen": "mlp_officiel", "nicolas dupont-aignan": "dupontaignan", "jordan bardella": "j_bardella",
	"bruno retailleau": "brunoretailleau", "fabien roussel": "fabien_roussel", "gabriel attal": "gabrielattal", "francois ruffin": "francois_ruffin",
	"eric zemmour": "zemmoureric", "david lisnard": "davidlisnard", "marine tondelier": "marinetondelier", "xavier bertrand": "xavierbertrand",
	"raphael glucksmann": "rglucks1", "edouard philippe": "ephilippe_lh", "florian philippot": "f_philippot", "juan branco": "anatolium",
	"francois asselineau": "f_asselineau", "dominique de villepin": "villepin", "natacha polony": "npolony", "nathalie arthaud": "n_arthaud",
	"anasse kazib": "anassekazib", "francis lalanne": "offlalanne", "karim bouamrane": "karim_bouamrane", "gilles platret": "gillesplatret",
	"olivier becht": "becht_olivier", "delphine batho": "delphinebatho", "selma labib": "selmalabib", "mira markovic": "douchkamarkovic",
	"teddy riner": "teddyriner", "sylvain durif": "greatmonarch369", "clara egger": "claraegger1",
	"benoit mathieu": "", "manolo mlekuz": "", "antoine mikolajczak": "", "erwan rohou": "", "jean-francois legendre": "", "augustin billetdoux": "", "joel cheve": "",
}

func realPeople() []livePerson {
	var people []livePerson
	for name, handle := range realAccounts {
		p := livePerson{ID: int64(len(people) + 1), Name: name}
		if handle != "" {
			p.Handles = []string{handle}
		}
		people = append(people, p)
	}
	return people
}

// TestLiveSearchesFitTheQueryLimit: every account and every name is asked
// for, in few searches, each accepted by SocialData.
func TestLiveSearchesFitTheQueryLimit(t *testing.T) {
	people := realPeople()
	candidates, media := candidateSearches(people), mediaSearches(liveMediaHandles, people)
	assert.LessOrEqual(t, len(candidates), 2)
	assert.LessOrEqual(t, len(media), 12)
	t.Logf("%d candidate searches, %d media searches", len(candidates), len(media))
	for _, s := range append(candidates, media...) {
		assert.LessOrEqual(t, len(s.terms), liveTermsLen, s.terms)
	}
	for _, h := range liveMediaHandles {
		for _, p := range people {
			for _, n := range p.names() {
				found := false
				for _, s := range media {
					found = found || strings.Contains(s.terms, "from:"+h) && strings.Contains(s.terms, n)
				}
				require.True(t, found, "%s for %s", h, n)
			}
		}
	}
}

func TestLiveMediaTweetNamesACandidate(t *testing.T) {
	people := []livePerson{{ID: 1, Name: "jean-luc melenchon", Handles: []string{"JLMelenchon"}}, {ID: 2, Name: "edouard philippe"},
		{ID: 3, Name: "marine le pen"}, {ID: 4, Name: "nicolas dupont-aignan"}, {ID: 5, Name: "dominique de villepin"}}
	for text, want := range map[string][]int64{
		"Jean-Luc Mélenchon répond à Marine Le Pen":             {1, 3},
		"« Non » : @JLMelenchon invité ce soir":                 {1},
		"Philippe, 42 ans, boulanger":                           nil,
		"Édouard Philippe au Havre":                             {2},
		"Les mélenchonistes en congrès":                         nil,
		"L'appel de Dupont-Aignan et de Dominique de Villepin.": {4, 5},
		"Le prince Édouard, Philippe de Belgique":               nil,
		"Un jlmelenchon sans arobase":                           nil,
		"Mort de Jean-Marie Le Pen":                             nil,
		"Marion Maréchal-Le Pen":                                nil,
	} {
		var st socialDataTweet
		st.ID, st.FullText, st.CreatedAt = "9", text, "2026-12-29T10:00:00.000000Z"
		st.User.ScreenName = "bfmtv"
		lt, ok := newLiveTweet(liveMedia, 9, st, people, []string{"BFMTV"})
		assert.Equal(t, want != nil, ok, text)
		assert.Equal(t, want, lt.Mentions, text)
		assert.Nil(t, lt.PersonID, "a media tweet is no candidate's")
	}
}

func liveJSON(id uint64, handle, text, more string) string {
	body, _ := json.Marshal(text)
	return fmt.Sprintf(`{"id_str":"%d","tweet_created_at":"2026-12-29T10:00:00.000000Z","full_text":%s,"user":{"screen_name":"%s","name":"N"}%s}`, id, body, handle, more)
}

func TestLiveReading(t *testing.T) {
	storer := setupTestDB(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, `TRUNCATE live_tweets, live_tweet_mentions, live_tweet_marks, live_tweet_spend`)
	require.NoError(t, err)
	alice, err := storer.FindOrInsertPersonWithType(ctx, "alice fenetre", "human")
	require.NoError(t, err)
	bob, err := storer.FindOrInsertPersonWithType(ctx, "bob volet", "human")
	require.NoError(t, err)
	require.NoError(t, storer.SetCandidate(ctx, alice, true))
	require.NoError(t, NewStore(storer).AddHandle(ctx, alice, "alicef"))
	require.NoError(t, NewStore(storer).AddHandle(ctx, bob, "bobv"))

	now := time.Date(2026, 12, 29, 10, 5, 0, 0, time.UTC)
	first := tweetIDAt(now.Add(-time.Minute))
	var asked []string
	var answers []string
	live := &Live{store: NewLiveStore(storer), limitUSD: 1, zone: time.UTC, now: func() time.Time { return now }, media: []string{"BFMTV"},
		source: &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, r.URL.Query().Get("query"))
			if len(answers) == 0 {
				_, _ = io.WriteString(w, `{"tweets":[]}`)
				return
			}
			answer := answers[0]
			answers = answers[1:]
			if answer == "fail" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, `{"next_cursor":"more","tweets":[`+answer+`]}`)
		})}}

	answers = []string{
		liveJSON(first+2, "AliceF", "Je voterai contre.", `,"quoted_status":{"full_text":"Et vous ?","user":{"screen_name":"x"}}`) + "," + liveJSON(first+1, "other", "not asked for", ""),
		liveJSON(first+3, "BFMTV", "Alice Fenêtre votera contre", "") + "," + liveJSON(first+4, "BFMTV", "La météo", ""),
	}
	require.NoError(t, live.Pass(ctx))
	require.Len(t, asked, 2, "a short page is the last one")
	assert.Contains(t, asked[0], fmt.Sprintf("(from:alicef) -filter:nativeretweets since_id:%d", tweetIDAt(now.Add(-liveLookback))))
	assert.NotContains(t, asked[0], "bobv", "only the candidates")

	var got string
	require.NoError(t, storer.Pool().QueryRow(ctx, `SELECT string_agg(concat_ws('|', tweet_id - $1, kind, person_id, handle, text, quoted_text, url), E'\n' ORDER BY tweet_id) FROM live_tweets`, int64(first)).Scan(&got))
	assert.Equal(t, fmt.Sprintf("2|candidate|%d|AliceF|Je voterai contre.|Et vous ?|https://x.com/AliceF/status/%d\n3|media|BFMTV|Alice Fenêtre votera contre||https://x.com/BFMTV/status/%d", alice, first+2, first+3), got)
	spent, _, err := live.store.Spent(ctx, now)
	require.NoError(t, err)
	assert.InDelta(t, 4*tweetUSD, spent, 1e-9)

	// The next reading starts after the last tweet; the media wait their turn.
	now, asked = now.Add(liveEvery), nil
	answers = []string{"fail"}
	require.ErrorIs(t, live.Pass(ctx), search.ErrUnavailable)
	require.NoError(t, live.Pass(ctx))
	require.Len(t, asked, 2)
	for _, q := range asked {
		assert.Contains(t, q, fmt.Sprintf("since_id:%d", first+2), "a failed search does not move the mark")
	}
	spent, _, err = live.store.Spent(ctx, now)
	require.NoError(t, err)
	assert.InDelta(t, 5*tweetUSD, spent, 1e-9, "an empty search costs a tweet, a failed one nothing")

	// A merge moves the tweets and the mentions.
	require.NoError(t, storer.MergePersons(ctx, alice, bob))
	var n int
	require.NoError(t, storer.Pool().QueryRow(ctx, `SELECT (SELECT count(*) FROM live_tweets WHERE person_id=$1) + (SELECT count(*) FROM live_tweet_mentions WHERE person_id=$1)`, bob).Scan(&n))
	assert.Equal(t, 2, n)

	// A service that ignores since_id stops the search.
	require.NoError(t, storer.SetCandidate(ctx, bob, true))
	var old []string
	for i := range uint64(liveStrays + 1) {
		old = append(old, liveJSON(1000+i, "alicef", "old", ""))
	}
	answers = []string{strings.Join(old, ",")}
	var ranged *RangeError
	require.ErrorAs(t, live.Pass(ctx), &ranged)

	// At the limit, nothing is asked any more, until the next month.
	live.limitUSD, asked = 2*livePageUSD, nil
	require.NoError(t, live.store.Charge(ctx, now, liveCandidate))
	var limit *LimitError
	err = live.Pass(ctx)
	require.ErrorAs(t, err, &limit)
	assert.Empty(t, asked)
	assert.Contains(t, live.Line(now), "limite du mois atteinte")
	now = now.AddDate(0, 0, 5)
	require.NoError(t, live.Pass(ctx))
	assert.Empty(t, live.Line(now))

	// At the credit reserve either.
	asked = nil
	live.gate = func(context.Context) error { return fmt.Errorf("reserve: %w", search.ErrQuota) }
	err = live.Pass(ctx)
	require.ErrorIs(t, err, search.ErrQuota)
	assert.Empty(t, asked)
	assert.Contains(t, live.Line(now), "réserve")
}

// TestLiveSurnamesOfOthers: a namesake is never taken for a candidate.
func TestLiveSurnamesOfOthers(t *testing.T) {
	for _, text := range []string{"L'affaire Markovic", "Florence Arthaud", "Les éditions Arthaud", "André Glucksmann, philosophe", "Rio Branco inondée",
		"Un film avec Yvan Attal", "Damien Philippot", "Le Pen, sans prénom",
		"Marie de Villepin expose", "Le gang des frères Zemmour", "Charles Asselineau, ami de Baudelaire"} {
		var st socialDataTweet
		st.FullText, st.User.ScreenName = text, "BFMTV"
		lt, ok := newLiveTweet(liveMedia, 9, st, realPeople(), liveMediaHandles)
		assert.False(t, ok, "%s: %v", text, lt.Mentions)
	}
}

func TestLiveSafeHandles(t *testing.T) {
	got := withSafeHandles([]livePerson{{ID: 1, Handles: []string{"Same", "good_1", "Good_1", "a OR b"}, Shared: []string{"Same"}}, {ID: 2, Handles: []string{"@x"}}})
	assert.Equal(t, []string{"good_1", "Good_1"}, got[0].Handles)
	assert.Empty(t, got[1].Handles)
}

// liveRig is a reading of two candidates and one media whose service is answer.
func liveRig(t *testing.T, answer func(query, cursor string) (int, string)) (live *Live, now *time.Time, asked *[]string) {
	storer := setupTestDB(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, `TRUNCATE live_tweets, live_tweet_mentions, live_tweet_marks, live_tweet_spend`)
	require.NoError(t, err)
	for name, handle := range map[string]string{"alice fenetre": "alicef", "bob volet": "bobv"} {
		id, err := storer.FindOrInsertPersonWithType(ctx, name, "human")
		require.NoError(t, err)
		require.NoError(t, storer.SetCandidate(ctx, id, true))
		require.NoError(t, NewStore(storer).AddHandle(ctx, id, handle))
	}
	at := time.Date(2026, 12, 29, 10, 5, 0, 0, time.UTC)
	now, asked = &at, &[]string{}
	return &Live{store: NewLiveStore(storer), limitUSD: 1, zone: time.UTC, now: func() time.Time { return at }, media: []string{"BFMTV"},
		source: &SocialData{api: testAPI(t, "SocialData", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			*asked = append(*asked, q.Get("query"))
			code, body := answer(q.Get("query"), q.Get("cursor"))
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		})}}, now, asked
}

func livePage(tweets ...string) string { return `{"tweets":[` + strings.Join(tweets, ",") + `]}` }

func (l *Live) stored(t *testing.T) (n int) {
	require.NoError(t, l.store.pool.QueryRow(context.Background(), `SELECT count(*) FROM live_tweets`).Scan(&n))
	return n
}

// TestLiveOddTweets: a tweet that cannot be one, or that the database would
// refuse, stops neither the others nor the next reading.
func TestLiveOddTweets(t *testing.T) {
	var id uint64
	odd := true
	live, now, asked := liveRig(t, func(query, _ string) (int, string) {
		if strings.Contains(query, "BFMTV") {
			return http.StatusOK, livePage()
		}
		if odd {
			undated := strings.Replace(liveJSON(id+2, "bobv", "b\x00", ""), "2026-12-29T10", "?", 1)
			return http.StatusOK, livePage(`{"id_str":"9","views_count":"12"}`, liveJSON(1<<63, "alicef", "far", ""), liveJSON(1<<63-1, "alicef", "far", ""), liveJSON(id+1, "alicef", "a", ""), undated)
		}
		return http.StatusOK, livePage(liveJSON(id+3, "alicef", "c", ""))
	})
	id = tweetIDAt(*now)
	require.NoError(t, live.Pass(context.Background()))
	assert.Equal(t, 2, live.stored(t))
	odd, *asked = false, nil
	*now = now.Add(liveEvery)
	require.NoError(t, live.Pass(context.Background()))
	assert.Contains(t, (*asked)[0], fmt.Sprintf("since_id:%d", id+2))
	assert.Equal(t, 3, live.stored(t))

	// A tweet that the database refuses is left out alone.
	at := *now
	bad := liveTweet{ID: id + 5, Kind: "other", Tweet: Tweet{CreatedAt: &at}}
	require.NoError(t, live.store.Save(context.Background(), "s", id+6, []liveTweet{bad, {ID: id + 6, Kind: liveMedia, Tweet: Tweet{CreatedAt: &at}}}))
	assert.Equal(t, 4, live.stored(t))
	gone := liveTweet{ID: id + 7, Kind: liveCandidate, PersonID: new(int64), Tweet: Tweet{CreatedAt: &at}}
	require.Error(t, live.store.Save(context.Background(), "s", id+7, []liveTweet{gone}), "a person who is gone is read again")
}

// TestLiveKeepsWhatItPaidFor: the new tweets of an answer out of its range are
// stored, and the error is said.
func TestLiveKeepsWhatItPaidFor(t *testing.T) {
	var id uint64
	live, now, _ := liveRig(t, func(query, _ string) (int, string) {
		if strings.Contains(query, "BFMTV") {
			return http.StatusOK, livePage()
		}
		tweets := []string{liveJSON(id, "alicef", "new", "")}
		for i := range uint64(liveStrays + 1) {
			tweets = append(tweets, liveJSON(1000+i, "alicef", "old", ""))
		}
		return http.StatusOK, livePage(tweets...)
	})
	id = tweetIDAt(*now)
	var ranged *RangeError
	require.ErrorAs(t, live.Pass(context.Background()), &ranged)
	assert.Equal(t, 1, live.stored(t))
}

// TestLiveRecordsWhatIsLost: an answer that is not understood is paid for, a
// refused request is not.
func TestLiveRecordsWhatIsLost(t *testing.T) {
	code, body := http.StatusOK, `{"tweets":[{`
	live, now, _ := liveRig(t, func(string, string) (int, string) { return code, body })
	require.Error(t, live.Pass(context.Background()))
	total, media, err := live.store.Spent(context.Background(), *now)
	require.NoError(t, err)
	assert.InDelta(t, 2*livePageUSD, total, 1e-9)
	assert.InDelta(t, livePageUSD, media, 1e-9)

	code = http.StatusBadRequest
	require.Error(t, live.Pass(context.Background()))
	again, _, err := live.store.Spent(context.Background(), *now)
	require.NoError(t, err)
	assert.InDelta(t, total, again, 1e-9)

	// The media stop at their part, the candidates go on.
	code, body = http.StatusOK, livePage()
	live.limitUSD = 2*livePageUSD/liveMediaShare - 0.0001
	*now = now.Add(liveMediaEvery)
	var limit *LimitError
	err = live.Pass(context.Background())
	require.ErrorAs(t, err, &limit)
	assert.True(t, limit.Media)
	assert.Contains(t, live.Line(*now), "médias en pause")
}

// TestLiveOneSearchFails: it stops no other, and the digest says it even when
// the daily collection is served.
func TestLiveOneSearchFails(t *testing.T) {
	live, now, asked := liveRig(t, func(query, _ string) (int, string) {
		if strings.Contains(query, "from:alicef") {
			return http.StatusInternalServerError, ""
		}
		return http.StatusOK, livePage()
	})
	t.Cleanup(func() { noteSearch(nil, *now) })
	require.Error(t, live.Pass(context.Background()))
	assert.Contains(t, strings.Join(*asked, " "), "BFMTV")
	noteSearch(nil, *now)
	assert.Empty(t, live.Line(*now))
	*now = now.Add(outageAfter)
	require.Error(t, live.Pass(context.Background()))
	assert.Contains(t, live.Line(*now), "échoue depuis 3 h")

	// The live reading does not clear the outage of the daily collection.
	noteSearch(search.ErrUnavailable, now.Add(-outageAfter))
	_ = live.Pass(context.Background())
	assert.NotEmpty(t, OutageLine(*now))
	assert.Empty(t, live.Line(*now), "said once")
}

// TestLiveMediaFail: a reading of the candidates alone does not hide that the
// media fail, at the real rhythm.
func TestLiveMediaFail(t *testing.T) {
	media := http.StatusInternalServerError
	live, now, _ := liveRig(t, func(query, _ string) (int, string) {
		if strings.Contains(query, "BFMTV") {
			return media, livePage()
		}
		return http.StatusOK, livePage()
	})
	for range 13 {
		_ = live.Pass(context.Background())
		*now = now.Add(liveEvery)
	}
	assert.Contains(t, live.Line(*now), "tweets des médias échoue depuis 3 h")
	media = http.StatusOK
	for range 2 {
		require.NoError(t, live.Pass(context.Background()))
		*now = now.Add(liveEvery)
	}
	assert.Empty(t, live.Line(*now))
}

// TestLiveSecondPageFails: the first page is stored, and the mark waits. An
// account that a person who is not a candidate has too is not read.
func TestLiveSecondPageFails(t *testing.T) {
	var id uint64
	live, now, asked := liveRig(t, func(query, cursor string) (int, string) {
		if strings.Contains(query, "BFMTV") {
			return http.StatusOK, livePage()
		}
		if cursor != "" || strings.Contains(query, "max_id") {
			return http.StatusInternalServerError, ""
		}
		var tweets []string
		for i := range uint64(20) {
			tweets = append(tweets, liveJSON(id-i, "alicef", "t", ""))
		}
		return http.StatusOK, livePage(tweets...)
	})
	id = tweetIDAt(*now)
	require.Error(t, live.Pass(context.Background()))
	assert.Equal(t, 20, live.stored(t))
	first := (*asked)[0]
	*asked = nil
	require.Error(t, live.Pass(context.Background()))
	assert.Equal(t, first, (*asked)[0])

	var party int64
	require.NoError(t, live.store.pool.QueryRow(context.Background(), `INSERT INTO persons (name) VALUES ('le parti') RETURNING id`).Scan(&party))
	_, err := live.store.pool.Exec(context.Background(), `INSERT INTO twitter_handles (person_id, handle) VALUES ($1, 'AliceF')`, party)
	require.NoError(t, err)
	people, err := live.store.Candidates(context.Background())
	require.NoError(t, err)
	for _, p := range withSafeHandles(people) {
		assert.NotContains(t, p.Handles, "alicef")
	}
}
