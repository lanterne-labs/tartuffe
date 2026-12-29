package twitter

import (
	"context"
	"errors"
	"fmt"
	"time"

	"digital-mirror/backend/storage"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
		SELECT p.id, p.name, COALESCE(array_agg(h.handle ORDER BY h.handle) FILTER (WHERE h.active), '{}')
		FROM persons p LEFT JOIN twitter_handles h ON h.person_id = p.id
		WHERE `+storage.CandidateSQL+`
		GROUP BY p.id, p.name
		ORDER BY p.id`)
	if err != nil {
		return nil, fmt.Errorf("live tweets: candidates: %w", err)
	}
	people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (livePerson, error) {
		var p livePerson
		err := row.Scan(&p.ID, &p.Name, &p.Handles)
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
// tweet that was not stored.
func (s *LiveStore) Save(ctx context.Context, search string, newest uint64, tweets []liveTweet) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, t := range tweets {
			if _, err := tx.Exec(ctx, `
				INSERT INTO live_tweets (tweet_id, kind, person_id, handle, author_name, text, is_reply, quoted_handle, quoted_text, url, posted_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT (tweet_id) DO NOTHING`,
				int64(t.ID), t.Kind, t.PersonID, t.AuthorHandle, t.AuthorName, t.Text, t.IsReply, t.QuotedHandle, t.QuotedText, t.URL, *t.CreatedAt); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO live_tweet_mentions (tweet_id, person_id) SELECT $1, unnest($2::bigint[]) ON CONFLICT DO NOTHING`,
				int64(t.ID), t.Mentions); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO live_tweet_marks (search, since_id) VALUES ($1, $2)
			ON CONFLICT (search) DO UPDATE SET since_id = GREATEST(live_tweet_marks.since_id, EXCLUDED.since_id)`, search, int64(newest))
		return err
	})
	if err != nil {
		return fmt.Errorf("live tweets: storing: %w", err)
	}
	return nil
}

// Spent is what the live searches cost in the month of at.
func (s *LiveStore) Spent(ctx context.Context, at time.Time) (float64, error) {
	var usd float64
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(usd), 0)::float8 FROM live_tweet_spend WHERE month = $1::date`, monthOf(at)).Scan(&usd); err != nil {
		return 0, fmt.Errorf("live tweets: reading the cost: %w", err)
	}
	return usd, nil
}

// Spend records one request that brought n tweets; none costs like one.
func (s *LiveStore) Spend(ctx context.Context, at time.Time, kind string, n int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO live_tweet_spend AS l (month, kind, requests, tweets, usd) VALUES ($1::date, $2, 1, $3, $4::float8)
		ON CONFLICT (month, kind) DO UPDATE SET requests = l.requests + 1, tweets = l.tweets + EXCLUDED.tweets, usd = l.usd + EXCLUDED.usd`,
		monthOf(at), kind, n, float64(max(n, 1))*tweetUSD)
	if err != nil {
		return fmt.Errorf("live tweets: recording the cost: %w", err)
	}
	return nil
}

func monthOf(at time.Time) string { return at.Format("2006-01") + "-01" }
