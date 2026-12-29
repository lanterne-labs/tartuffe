package twitter

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"digital-mirror/backend/storage"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
)

func init() {
	storage.RegisterPersonTable(storage.PersonTable{
		Name:       "live_tweets",
		RepointSQL: `UPDATE live_tweets SET person_id=$2 WHERE person_id=$1`,
	})
	storage.RegisterPersonTable(storage.PersonTable{
		Name:       "live_tweet_mentions",
		RepointSQL: `UPDATE live_tweet_mentions m SET person_id=$2 WHERE m.person_id=$1 AND NOT EXISTS (SELECT 1 FROM live_tweet_mentions x WHERE x.tweet_id=m.tweet_id AND x.person_id=$2)`,
		CleanupSQL: `DELETE FROM live_tweet_mentions WHERE person_id=$1`,
	})
}

// LiveStore keeps the live tweets, where each search stopped and the cost.
type LiveStore struct{ pool *pgxpool.Pool }

// NewLiveStore binds a LiveStore to the shared connection pool.
func NewLiveStore(s *storage.PostgresStorer) *LiveStore { return &LiveStore{pool: s.Pool()} }

// liveTweet is a tweet to store: PersonID for a candidate's own, Mentions
// for the candidates a media tweet names.
type liveTweet struct {
	ID   uint64
	Kind string
	Tweet
	PersonID                 *int64
	Mentions                 []int64
	QuotedHandle, QuotedText string
}

// Candidates lists the candidates with their active accounts, in a stable
// order: the searches, and so their marks, follow it.
func (s *LiveStore) Candidates(ctx context.Context) ([]livePerson, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.name, COALESCE(array_agg(h.handle ORDER BY h.handle) FILTER (WHERE h.active), '{}'),
			COALESCE(array_agg(h.handle) FILTER (WHERE h.active AND EXISTS (
				SELECT 1 FROM twitter_handles o WHERE o.active AND lower(o.handle) = lower(h.handle) AND o.person_id <> h.person_id)), '{}')
		FROM persons p LEFT JOIN twitter_handles h ON h.person_id = p.id
		WHERE `+storage.CandidateSQL+`
		GROUP BY p.id, p.name
		ORDER BY p.id`)
	if err != nil {
		return nil, fmt.Errorf("live tweets: candidates: %w", err)
	}
	people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (livePerson, error) {
		var p livePerson
		err := row.Scan(&p.ID, &p.Name, &p.Handles, &p.Shared)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("live tweets: candidates: %w", err)
	}
	return people, nil
}

// Mark is the newest tweet the search has read; 0 for a new search.
func (s *LiveStore) Mark(ctx context.Context, search string) (uint64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT since_id FROM live_tweet_marks WHERE search = $1`, search).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("live tweets: reading the mark: %w", err)
	}
	return uint64(id), nil
}

// Save stores the tweets and moves the mark, together: a mark never passes a
// tweet that was not stored, unless the database refuses the tweet itself.
func (s *LiveStore) Save(ctx context.Context, search string, newest uint64, tweets []liveTweet) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, t := range tweets {
			err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { return insertLive(ctx, tx, t) })
			if refusedTweet(err) {
				log.Error().Err(err).Uint64("tweet", t.ID).Msg("twitter: a live tweet that the database refuses is left out")
				continue
			}
			if err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO live_tweet_marks (search, since_id) VALUES ($1, $2)
			ON CONFLICT (search) DO UPDATE SET since_id = EXCLUDED.since_id`, search, int64(newest))
		return err
	})
	if err != nil {
		return fmt.Errorf("live tweets: storing: %w", err)
	}
	return nil
}

func insertLive(ctx context.Context, tx pgx.Tx, t liveTweet) error {
	// Postgres has no NUL character in a text.
	clean := func(s string) string { return strings.ReplaceAll(s, "\x00", "") }
	if _, err := tx.Exec(ctx, `
		INSERT INTO live_tweets (tweet_id, kind, person_id, handle, author_name, text, is_reply, quoted_handle, quoted_text, url, posted_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT (tweet_id) DO NOTHING`,
		int64(t.ID), t.Kind, t.PersonID, t.AuthorHandle, clean(t.AuthorName), clean(t.Text), t.IsReply, clean(t.QuotedHandle), clean(t.QuotedText), t.URL, *t.CreatedAt); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO live_tweet_mentions (tweet_id, person_id) SELECT $1, unnest($2::bigint[]) ON CONFLICT DO NOTHING`,
		int64(t.ID), t.Mentions)
	return err
}

// refusedTweet reports whether the database refuses the content of a tweet
// (classes 22 and 23), which no new try changes. A person who is gone
// (foreign key) is not one: they were merged, and the next reading knows it.
func refusedTweet(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "23")) && pg.Code != "23503"
}

// Spent is what the live searches cost in the month of at, and the part of
// the media in it.
func (s *LiveStore) Spent(ctx context.Context, at time.Time) (total, media float64, err error) {
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(usd), 0)::float8, COALESCE(sum(usd) FILTER (WHERE kind = $2), 0)::float8
		FROM live_tweet_spend WHERE month = $1::date`, monthOf(at), liveMedia).Scan(&total, &media); err != nil {
		return 0, 0, fmt.Errorf("live tweets: reading the cost: %w", err)
	}
	return total, media, nil
}

// Charge records a request before it is made, at the price of a full page.
func (s *LiveStore) Charge(ctx context.Context, at time.Time, kind string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO live_tweet_spend AS l (month, kind, requests, usd) VALUES ($1::date, $2, 1, $3::float8)
		ON CONFLICT (month, kind) DO UPDATE SET requests = l.requests + 1, usd = l.usd + EXCLUDED.usd`,
		monthOf(at), kind, livePageUSD)
	if err != nil {
		return fmt.Errorf("live tweets: recording the cost: %w", err)
	}
	return nil
}

// Settle replaces the price of the last Charge with what the answer cost.
func (s *LiveStore) Settle(ctx context.Context, at time.Time, kind string, tweets int, usd float64) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE live_tweet_spend SET tweets = tweets + $3, usd = usd + $4::float8 WHERE month = $1::date AND kind = $2`,
		monthOf(at), kind, tweets, usd-livePageUSD)
	if err != nil {
		return fmt.Errorf("live tweets: recording the cost: %w", err)
	}
	return nil
}

func monthOf(at time.Time) string { return at.Format("2006-01") + "-01" }
