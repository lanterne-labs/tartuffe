package twitter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"digital-mirror/backend/search"
	"digital-mirror/backend/storage"
	"digital-mirror/backend/util"

	"github.com/rs/zerolog/log"
)

const (
	liveCandidate = "candidate"
	liveMedia     = "media"

	// The tweets are read from 07:00 to 23:00, Paris time.
	liveFromHour, liveToHour = 7, 23
	// liveEvery is the pause between two readings of the candidates' accounts,
	// and liveMediaEvery between two of the media: those take about five times
	// more searches, and a search that finds nothing is paid like a tweet.
	liveEvery      = 15 * time.Minute
	liveMediaEvery = 30 * time.Minute
	// liveLookback is how far back a search goes without a recent mark: over
	// the night, not over a week without the worker.
	liveLookback = 12 * time.Hour
	// livePages bounds one search.
	livePages = 10
	// liveShortPage is a page that is the last one: a full page has about 20
	// tweets, and asking for the page after the last is paid for.
	liveShortPage = 10
	// livePageUSD is the price of a full page, kept free under the limit.
	livePageUSD = 20 * tweetUSD
	// tweetUSD is the price of a tweet, and of a search that finds none.
	tweetUSD = 0.0002
	// defaultLiveUSD is the monthly limit.
	defaultLiveUSD = 5.0
	// maxQueryLen is the longest query that SocialData accepts (422 above).
	maxQueryLen = 512
	noRetweets  = " -filter:nativeretweets"
	// liveTermsLen is what a query has left for its terms, beside the filter,
	// " since_id:" and " max_id:" with ids of 20 digits.
	liveTermsLen = maxQueryLen - len(noRetweets) - 30 - 28
)

// liveMediaHandles are the media whose tweets that name a candidate are read:
// mainstream and independent, of every leaning. Checked on 2026-12-29. Le
// Monde, Libération, Politis, Ouest-France, Mediapart, Arrêt sur images and
// Reporterre are left out: they no longer post on X.
var liveMediaHandles = []string{
	"afpfr", "franceinfo", "BFMTV", "LCI", "TF1Info", "franceinter", "RTLFrance", "Europe1", "Le_Figaro",
	"le_Parisien", "LesEchos", "publicsenat", "LCP", "blast_france", "streetpress", "Lesjoursfr", "LeMediaTV",
	"MarianneleMag", "Causeur", "Valeurs", "lopinion_fr",
}

// commonSurnames are the surnames of candidates that many others bear, or
// that are first names or words: these candidates are searched by full name.
var commonSurnames = []string{"philippe", "bertrand", "roussel", "mathieu", "lalanne", "legendre", "cheve", "martin", "bernard", "petit"}

// LimitError is a reading that stops: the month's limit is reached.
type LimitError struct{ USD, LimitUSD float64 }

func (e *LimitError) Error() string {
	return fmt.Sprintf("live tweets: %.2f USD spent this month, limit %.2f USD", e.USD, e.LimitUSD)
}

// Live reads the new tweets of the candidates, and those of the media that
// name one, several times an hour into live_tweets.
type Live struct {
	source   *SocialData
	store    *LiveStore
	gate     func(ctx context.Context) error
	limitUSD float64
	zone     *time.Location
	now      func() time.Time
	media    []string

	lastMedia time.Time

	mu           sync.Mutex
	failing      error
	failingSince time.Time
}

// LiveFromEnv is the reading of SOCIALDATA_API_KEY; nil without the key or
// with LIVE_TWEETS_MONTHLY_USD=0. gate refuses a reading while the account is
// at the reserve of the daily watch.
func LiveFromEnv(storer *storage.PostgresStorer, gate func(ctx context.Context) error) *Live {
	limit := defaultLiveUSD
	if v := os.Getenv("LIVE_TWEETS_MONTHLY_USD"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f >= 0 && f <= 1000) {
			log.Error().Str("value", v).Msg("twitter: LIVE_TWEETS_MONTHLY_USD is not an amount; no live reading")
			return nil
		}
		limit = f
	}
	if limit == 0 {
		return nil
	}
	source, err := NewSocialDataFromEnv()
	if err != nil {
		log.Warn().Err(err).Msg("twitter: no live reading")
		return nil
	}
	zone, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		log.Error().Err(err).Msg("twitter: no live reading: time zone")
		return nil
	}
	return &Live{source: source, store: NewLiveStore(storer), gate: gate, limitUSD: limit, zone: zone, now: time.Now, media: liveMediaHandles}
}

// Run reads until ctx ends, beside the tasks: a task can run for hours.
func (l *Live) Run(ctx context.Context) {
	tick := time.NewTicker(liveEvery)
	defer tick.Stop()
	for {
		if h := l.now().In(l.zone).Hour(); h >= liveFromHour && h < liveToHour {
			err := l.Pass(ctx)
			if ctx.Err() != nil {
				return
			}
			l.note(err)
			if err != nil {
				log.Warn().Err(err).Msg("twitter: live reading failed; the next one starts from the same tweet")
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

func (l *Live) note(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil && l.failing == nil {
		l.failingSince = l.now()
	}
	l.failing = err
}

// Line is the line of the daily digest: empty while the reading works.
func (l *Live) Line(now time.Time) string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var limit *LimitError
	switch {
	case l.failing == nil:
		return ""
	case errors.As(l.failing, &limit):
		return fmt.Sprintf("lecture rapide des tweets en pause : limite du mois atteinte (%s $)", strings.Replace(fmt.Sprintf("%.2f", limit.LimitUSD), ".", ",", 1))
	case errors.Is(l.failing, search.ErrQuota):
		return "lecture rapide des tweets en pause : le crédit SocialData est à sa réserve"
	case errors.Is(l.failing, search.ErrUnavailable) || now.Sub(l.failingSince) < outageAfter:
		return "" // OutageLine says the first
	}
	return fmt.Sprintf("la lecture rapide des tweets échoue depuis %d h", int(now.Sub(l.failingSince).Hours()))
}

// liveSearch is one search: key names its mark.
type liveSearch struct{ key, kind, terms string }

// Pass reads what is new once. A search that fails does not stop the others,
// unless the limit or the credit stops them all.
func (l *Live) Pass(ctx context.Context) error {
	if l.gate != nil {
		if err := l.gate(ctx); err != nil {
			return err
		}
	}
	people, err := l.store.Candidates(ctx)
	if err != nil {
		return err
	}
	searches := candidateSearches(people)
	if now := l.now(); now.Sub(l.lastMedia) >= liveMediaEvery-time.Minute {
		searches = append(searches, mediaSearches(l.media, people)...)
		l.lastMedia = now
	}
	var failed []error
	for _, s := range searches {
		err := l.read(ctx, s, people)
		if err == nil {
			continue
		}
		failed = append(failed, err)
		var limit *LimitError
		if ctx.Err() != nil || errors.As(err, &limit) || errors.Is(err, search.ErrQuota) || errors.Is(err, search.ErrUnavailable) {
			break
		}
	}
	return errors.Join(failed...)
}

// read runs one search from its mark, stores what it finds and moves the mark.
func (l *Live) read(ctx context.Context, s liveSearch, people []livePerson) error {
	mark, err := l.store.Mark(ctx, s.key)
	if err != nil {
		return err
	}
	since := max(mark, tweetIDAt(l.now().Add(-liveLookback)))
	base := fmt.Sprintf("%s%s since_id:%d", s.terms, noRetweets, since)

	var found []liveTweet
	seen := make(map[uint64]bool)
	asked, cursor, newest, oldest, strays := base, "", since, uint64(0), 0
	for page := 1; ; page++ {
		month := l.now().In(l.zone)
		spent, err := l.store.Spent(ctx, month)
		if err != nil {
			return err
		}
		if spent+livePageUSD > l.limitUSD {
			return &LimitError{USD: spent, LimitUSD: l.limitUSD}
		}
		tweets, next, err := l.source.searchOnce(ctx, asked, cursor)
		if err != nil {
			if ctx.Err() == nil {
				noteSearch(err, l.now())
			}
			return fmt.Errorf("live tweets: %w", err)
		}
		if err := l.store.Spend(ctx, month, s.kind, len(tweets)); err != nil {
			return err
		}
		fresh := 0
		for _, t := range tweets {
			id := tweetNumber(t.ID)
			if id <= since {
				strays++
				continue
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			fresh++
			newest = max(newest, id)
			if oldest == 0 || id < oldest {
				oldest = id
			}
			if lt, ok := newLiveTweet(s.kind, id, t, people, l.media); ok {
				found = append(found, lt)
			}
		}
		if strays > maxStrays {
			return &RangeError{Service: l.source.api.name, Strays: strays}
		}
		if fresh == 0 || len(tweets) < liveShortPage {
			break
		}
		if page == livePages {
			log.Warn().Str("search", s.key).Msg("twitter: live search cut; its oldest tweets are left out")
			break
		}
		if cursor = next; cursor == "" {
			asked = fmt.Sprintf("%s max_id:%d", base, oldest-1)
		}
	}
	noteSearch(nil, l.now())
	if err := l.store.Save(ctx, s.key, newest, found); err != nil {
		return err
	}
	if len(found) > 0 {
		log.Info().Str("search", s.key).Int("tweets", len(found)).Msg("twitter: live tweets stored")
	}
	return nil
}

// newLiveTweet is what is stored of a tweet; false for one that is not from
// an account asked for, is a retweet or, from a media, names no candidate.
func newLiveTweet(kind string, id uint64, t socialDataTweet, people []livePerson, media []string) (liveTweet, bool) {
	tw := t.tweet()
	if tw.IsRetweet || tw.CreatedAt == nil {
		return liveTweet{}, false
	}
	lt := liveTweet{ID: id, Kind: kind, Tweet: tw}
	if t.Quoted != nil {
		lt.QuotedHandle, lt.QuotedText = t.Quoted.User.ScreenName, t.Quoted.FullText
	}
	is := func(h string) bool { return strings.EqualFold(h, tw.AuthorHandle) }
	if kind == liveCandidate {
		i := slices.IndexFunc(people, func(p livePerson) bool { return slices.ContainsFunc(p.Handles, is) })
		if i < 0 {
			return liveTweet{}, false
		}
		lt.PersonID = &people[i].ID
		return lt, true
	}
	if !slices.ContainsFunc(media, is) {
		return liveTweet{}, false
	}
	words := foldWords(tw.Text)
	for _, p := range people {
		if slices.ContainsFunc(p.names(), func(n string) bool { return strings.Contains(words, foldWords(n)) }) {
			lt.Mentions = append(lt.Mentions, p.ID)
		}
	}
	return lt, len(lt.Mentions) > 0
}

// livePerson is a candidate and their active accounts.
type livePerson struct {
	ID      int64
	Name    string
	Handles []string
}

// names are the ways a tweet names the person: the surname, or the full name
// when others bear it, and the accounts.
func (p livePerson) names() []string {
	words := strings.Fields(util.RemoveAccents(strings.ToLower(p.Name)))
	if len(words) == 0 {
		return nil
	}
	last := words[len(words)-1]
	name := last
	switch {
	case slices.Contains(commonSurnames, last):
		name = strings.Join(words, " ")
	case len(words) > 2 && (words[len(words)-2] == "le" || words[len(words)-2] == "la"):
		name = words[len(words)-2] + " " + last
	}
	out := []string{name}
	for _, h := range p.Handles {
		out = append(out, "@"+h)
	}
	return out
}

// foldWords is s in lower case, without accents, as words between spaces, so
// a name is found only as whole words. "_" is part of an account name.
func foldWords(s string) string {
	words := strings.FieldsFunc(util.RemoveAccents(strings.ToLower(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
	return " " + strings.Join(words, " ") + " "
}

func candidateSearches(people []livePerson) []liveSearch {
	var from []string
	for _, p := range people {
		for _, h := range p.Handles {
			from = append(from, "from:"+h)
		}
	}
	var out []liveSearch
	for _, terms := range anyOf(from, liveTermsLen) {
		out = append(out, liveSearch{key: terms, kind: liveCandidate, terms: terms})
	}
	return out
}

// mediaSearches asks every account for every name, in the split of the two
// lists that takes the fewest searches.
func mediaSearches(media []string, people []livePerson) []liveSearch {
	var from, names []string
	for _, h := range media {
		from = append(from, "from:"+h)
	}
	for _, p := range people {
		for _, n := range p.names() {
			if strings.ContainsAny(n, " -") {
				n = `"` + n + `"`
			}
			names = append(names, n)
		}
	}
	var best []liveSearch
	for room := 60; room <= liveTermsLen-60; room += 10 {
		accounts, named := anyOf(from, room), anyOf(names, liveTermsLen-1-room)
		if best != nil && len(accounts)*len(named) >= len(best) {
			continue
		}
		best = nil
		for _, a := range accounts {
			for _, n := range named {
				best = append(best, liveSearch{key: a + " " + n, kind: liveMedia, terms: a + " " + n})
			}
		}
	}
	return best
}

// anyOf joins the terms with OR in groups of at most room characters.
func anyOf(terms []string, room int) []string {
	var out []string
	group := ""
	for _, t := range terms {
		if group != "" && len(group)+len(" OR ")+len(t)+2 > room {
			out = append(out, "("+group+")")
			group = ""
		}
		if group != "" {
			group += " OR "
		}
		group += t
	}
	if group != "" {
		out = append(out, "("+group+")")
	}
	return out
}

// tweetIDAt is the smallest id of a tweet posted at t: an id holds its time.
func tweetIDAt(t time.Time) uint64 {
	const epoch = 1288834974657
	if ms := t.UnixMilli(); ms > epoch {
		return uint64(ms-epoch) << 22
	}
	return 0
}
