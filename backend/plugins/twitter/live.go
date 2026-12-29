package twitter

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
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
	// and liveMediaEvery between two of the media: those take about six times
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
	// defaultLiveUSD is the monthly limit, and liveMediaShare the part of it
	// that the media can use: the candidates' accounts keep the rest.
	defaultLiveUSD = 5.0
	liveMediaShare = 0.6
	// liveStrays is how many tweets out of its range a search accepts: with
	// more, the service ignores since_id.
	liveStrays = 3
	// liveClockSkew is how far in the future the id of a tweet can be.
	liveClockSkew = 5 * time.Minute
	// liveOutage is how many searches in a row are not served before the
	// reading stops until the next one.
	liveOutage = 3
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

// ownSurnames are the surnames that name their candidate alone. Any other
// candidate is searched by full name: the press also writes about Yvan Attal,
// Florence Arthaud, Marie de Villepin and the other Le Pens.
var ownSurnames = []string{"melenchon", "dupont-aignan", "bardella", "retailleau", "lisnard", "tondelier"}

// handleShape is what X accepts as an account name: anything else would change
// the query.
var handleShape = regexp.MustCompile(`^[A-Za-z0-9_]{1,15}$`)

// LimitError is a reading that stops: the month's limit is reached, or the
// media's part of it.
type LimitError struct {
	USD, LimitUSD float64
	Media         bool
}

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

	mu sync.Mutex
	// failing is by kind of search: the media are not read each time, and a
	// reading without them says nothing about theirs.
	failing map[string]liveFailure
}

// liveFailure is the last error of a kind of search, and when it began to fail.
type liveFailure struct {
	err   error
	since time.Time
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
	// One request is one record of its cost, and the next reading is the retry.
	source.api.retryDelays = nil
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

func (l *Live) note(kind string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		delete(l.failing, kind)
		return
	}
	f, already := l.failing[kind]
	if !already {
		f.since = l.now()
	}
	f.err = err
	if l.failing == nil {
		l.failing = make(map[string]liveFailure)
	}
	l.failing[kind] = f
}

// Line is the line of the daily digest: empty while the reading works. The
// candidates' accounts come before the media.
func (l *Live) Line(now time.Time) string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if s := l.failing[liveCandidate].line(now, "la lecture rapide des tweets"); s != "" {
		return s
	}
	return l.failing[liveMedia].line(now, "la lecture rapide des tweets des médias")
}

func (f liveFailure) line(now time.Time, what string) string {
	var limit *LimitError
	switch {
	case f.err == nil:
		return ""
	case errors.As(f.err, &limit) && limit.Media:
		return "lecture rapide des tweets des médias en pause : leur part de la limite du mois est atteinte"
	case errors.As(f.err, &limit):
		return fmt.Sprintf("lecture rapide des tweets en pause : limite du mois atteinte (%s $)", strings.Replace(fmt.Sprintf("%.2f", limit.LimitUSD), ".", ",", 1))
	case errors.Is(f.err, search.ErrQuota):
		return "lecture rapide des tweets en pause : le crédit SocialData est à sa réserve"
	case now.Sub(f.since) < outageAfter || OutageLine(now) != "":
		return "" // OutageLine says it already
	}
	return fmt.Sprintf("%s échoue depuis %d h", what, int(now.Sub(f.since).Hours()))
}

// liveSearch is one search: key names its mark.
type liveSearch struct{ key, kind, terms string }

// Pass reads what is new once. A search that fails does not stop the others,
// unless the limit, the credit or an outage stops them all.
func (l *Live) Pass(ctx context.Context) error {
	failed, err := l.pass(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		l.note(liveCandidate, err)
		return err
	}
	var all []error
	for kind, errs := range failed {
		l.note(kind, errors.Join(errs...))
		all = append(all, errs...)
	}
	return errors.Join(all...)
}

// pass is the errors of each kind of search that it ran, or why it ran none.
func (l *Live) pass(ctx context.Context) (map[string][]error, error) {
	if l.gate != nil {
		if err := l.gate(ctx); err != nil {
			return nil, err
		}
	}
	people, err := l.store.Candidates(ctx)
	if err != nil {
		return nil, err
	}
	people = withSafeHandles(people)
	searches := candidateSearches(people)
	if now := l.now(); now.Sub(l.lastMedia) >= liveMediaEvery-time.Minute {
		searches = append(searches, mediaSearches(l.media, people)...)
		l.lastMedia = now
	}
	failed := make(map[string][]error)
	unserved := 0
	for _, s := range searches {
		err := l.read(ctx, s, people)
		if err == nil {
			unserved = 0
			failed[s.kind] = append(failed[s.kind], nil) // errors.Join drops it
			continue
		}
		failed[s.kind] = append(failed[s.kind], err)
		if errors.Is(err, search.ErrUnavailable) {
			unserved++
		}
		var limit *LimitError
		if ctx.Err() != nil || errors.As(err, &limit) || errors.Is(err, search.ErrQuota) || unserved == liveOutage {
			break
		}
	}
	return failed, nil
}

// read runs one search from its mark, stores what it finds and moves the mark.
func (l *Live) read(ctx context.Context, s liveSearch, people []livePerson) error {
	mark, err := l.store.Mark(ctx, s.key)
	if err != nil {
		return err
	}
	since, top := tweetIDAt(l.now().Add(-liveLookback)), tweetIDAt(l.now().Add(liveClockSkew))
	if mark <= top { // a later one is no tweet's: it would hide every tweet
		since = max(since, mark)
	}
	base := fmt.Sprintf("%s%s since_id:%d", s.terms, noRetweets, since)

	var found []liveTweet
	seen := make(map[uint64]bool)
	asked, cursor, newest, oldest, strays, future := base, "", since, uint64(0), 0, false
	// keep stores what the pages before an error brought, without moving the
	// mark: the next reading asks for the rest again.
	keep := func(err error) error {
		if len(found) == 0 {
			return err
		}
		return errors.Join(err, l.store.Save(ctx, s.key, since, found))
	}
	for page := 1; ; page++ {
		month := l.now().In(l.zone)
		if err := l.underLimit(ctx, month, s.kind); err != nil {
			return keep(err)
		}
		// The price of a full page is recorded first: an answer that is lost
		// or not understood is paid for too.
		if err := l.store.Charge(ctx, month, s.kind); err != nil {
			return err
		}
		tweets, next, err := l.source.searchRaw(ctx, asked, cursor)
		if err != nil {
			if notSold(err) {
				err = errors.Join(err, l.store.Settle(ctx, month, s.kind, 0, 0))
			}
			return keep(fmt.Errorf("live tweets: %w", err))
		}
		if err := l.store.Settle(ctx, month, s.kind, len(tweets), float64(max(len(tweets), 1))*tweetUSD); err != nil {
			return err
		}
		fresh := 0
		var unread error
		read := 0
		for _, raw := range tweets {
			t, err := l.source.decode(raw)
			if err != nil {
				log.Error().Err(err).Str("search", s.key).Msg("twitter: a live tweet that cannot be read is left out")
				unread = err
				continue
			}
			read++
			id := tweetNumber(t.ID)
			if id == since || seen[id] {
				continue
			}
			if id < since || id > top {
				strays++
				future = future || id > top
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
		if unread != nil && read == 0 {
			return keep(fmt.Errorf("live tweets: %w", unread))
		}
		if strays > liveStrays {
			err := &RangeError{Service: l.source.api.name, Strays: strays}
			if future {
				return keep(err)
			}
			// The old tweets come last: all the new ones are read.
			return errors.Join(err, l.store.Save(ctx, s.key, newest, found))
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
	if err := l.store.Save(ctx, s.key, newest, found); err != nil {
		return err
	}
	if len(found) > 0 {
		log.Info().Str("search", s.key).Int("tweets", len(found)).Msg("twitter: live tweets stored")
	}
	return nil
}

// underLimit is nil while one more page keeps the month under the limit.
func (l *Live) underLimit(ctx context.Context, month time.Time, kind string) error {
	total, media, err := l.store.Spent(ctx, month)
	if err != nil {
		return err
	}
	if total+livePageUSD > l.limitUSD {
		return &LimitError{USD: total, LimitUSD: l.limitUSD}
	}
	if part := l.limitUSD * liveMediaShare; kind == liveMedia && media+livePageUSD > part {
		return &LimitError{USD: media, LimitUSD: part, Media: true}
	}
	return nil
}

// notSold reports whether a request that failed cost nothing: the service
// refused it, or was never reached.
func notSold(err error) bool {
	var refused *StatusError
	var network *net.OpError
	return errors.As(err, &refused) || errors.As(err, &network) && network.Op == "dial"
}

// newLiveTweet is what is stored of a tweet; false for one that is not from
// an account asked for, is a retweet or, from a media, names no candidate.
func newLiveTweet(kind string, id uint64, t socialDataTweet, people []livePerson, media []string) (liveTweet, bool) {
	tw := t.tweet()
	if tw.IsRetweet || strings.HasPrefix(tw.Text, "RT @") {
		return liveTweet{}, false
	}
	at := tweetTime(id)
	tw.CreatedAt = &at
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

// livePerson is a candidate and their active accounts; Shared are those that
// another person of the database has too.
type livePerson struct {
	ID              int64
	Name            string
	Handles, Shared []string
}

// withSafeHandles leaves out the accounts that cannot be trusted: one that is
// not an account name, and one that another person has too, since a tweet
// must never be stored as the words of the wrong one.
func withSafeHandles(people []livePerson) []livePerson {
	out := slices.Clone(people)
	for i, p := range out {
		out[i].Handles = nil
		for _, h := range p.Handles {
			if !handleShape.MatchString(h) || slices.Contains(p.Shared, h) {
				log.Warn().Str("handle", h).Str("person", p.Name).Msg("twitter: live reading leaves out an account: not an account name, or another person has it")
				continue
			}
			out[i].Handles = append(out[i].Handles, h)
		}
	}
	return out
}

// names are the ways a tweet names the person: the full name, or the surname
// when it is theirs alone, and the accounts.
func (p livePerson) names() []string {
	words := strings.Fields(strings.ReplaceAll(util.RemoveAccents(strings.ToLower(p.Name)), `"`, " "))
	if len(words) == 0 {
		return nil
	}
	name := strings.Join(words, " ")
	if last := words[len(words)-1]; slices.Contains(ownSurnames, last) {
		name = last
	}
	out := []string{name}
	for _, h := range p.Handles {
		out = append(out, "@"+h)
	}
	return out
}

// foldWords is s in lower case, without accents, as words between spaces, so
// a name is found only as whole words. "_" and the "@" before it are part of
// an account name. A punctuation mark stays, as "|": "Édouard, Philippe" is
// not one name.
func foldWords(s string) string {
	var b strings.Builder
	for _, r := range util.RemoveAccents(strings.ToLower(s)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			b.WriteRune(r)
		case r == '@':
			b.WriteString(" @")
		case strings.ContainsRune(".,;:!?()/|\n", r):
			b.WriteString(" | ")
		default:
			b.WriteByte(' ')
		}
	}
	return " " + strings.Join(strings.Fields(b.String()), " ") + " "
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

// tweetEpoch is the time, in Unix milliseconds, from which the ids count.
const tweetEpoch = 1288834974657

// tweetIDAt is the smallest id of a tweet posted at t: an id holds its time.
func tweetIDAt(t time.Time) uint64 {
	if ms := t.UnixMilli(); ms > tweetEpoch {
		return uint64(ms-tweetEpoch) << 22
	}
	return 0
}

// tweetTime is when the tweet was posted.
func tweetTime(id uint64) time.Time { return time.UnixMilli(int64(id>>22) + tweetEpoch).UTC() }
