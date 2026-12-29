package twitter

import (
	"context"
	"encoding/json"
	"errors"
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
		"Jean-Luc Mélenchon répond à Marine Le Pen":      {1, 3},
		"« Non » : @JLMelenchon invité ce soir":          {1},
		"Philippe, 42 ans, boulanger":                    nil,
		"Édouard Philippe au Havre":                      {2},
		"Les mélenchonistes en congrès":                  nil,
		"L'appel de Dupont-Aignan et de D. de Villepin.": {4, 5},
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
	spent, err := live.store.Spent(ctx, now)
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
	spent, err = live.store.Spent(ctx, now)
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
	for i := range uint64(maxStrays + 1) {
		old = append(old, liveJSON(1000+i, "alicef", "old", ""))
	}
	answers = []string{strings.Join(old, ",")}
	var ranged *RangeError
	require.ErrorAs(t, live.Pass(ctx), &ranged)

	// At the limit, nothing is asked any more, until the next month.
	live.limitUSD, asked = livePageUSD+2.5*tweetUSD, nil
	var limit *LimitError
	err = live.Pass(ctx)
	require.ErrorAs(t, err, &limit)
	assert.Empty(t, asked)
	live.note(err)
	assert.Contains(t, live.Line(now), "limite du mois atteinte")
	now = now.AddDate(0, 0, 5)
	require.NoError(t, live.Pass(ctx))
	live.note(nil)
	assert.Empty(t, live.Line(now))

	// At the credit reserve either.
	asked = nil
	live.gate = func(context.Context) error { return fmt.Errorf("reserve: %w", search.ErrQuota) }
	err = live.Pass(ctx)
	require.ErrorIs(t, err, search.ErrQuota)
	assert.Empty(t, asked)
	live.note(errors.Join(err))
	assert.Contains(t, live.Line(now), "réserve")
}
