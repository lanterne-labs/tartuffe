-- +goose Up
-- The tweets read during the day, minutes after they are posted
-- (backend/plugins/twitter/live.go), for the tools that react to the news.
-- They are apart from source_documents, and no fact is extracted from them:
-- the daily collection still reads the candidates' tweets for that. A media
-- tweet has no person_id, so a journalist's words are never a candidate's; the
-- candidates it names are in live_tweet_mentions.
CREATE TABLE IF NOT EXISTS live_tweets (
    tweet_id      BIGINT PRIMARY KEY,
    kind          TEXT NOT NULL CHECK (kind IN ('candidate', 'media')),
    person_id     BIGINT REFERENCES persons(id) ON DELETE CASCADE,
    handle        TEXT NOT NULL,
    author_name   TEXT NOT NULL,
    text          TEXT NOT NULL,
    is_reply      BOOLEAN NOT NULL DEFAULT FALSE,
    quoted_handle TEXT NOT NULL DEFAULT '',
    quoted_text   TEXT NOT NULL DEFAULT '',
    url           TEXT NOT NULL,
    posted_at     TIMESTAMPTZ NOT NULL,
    read_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((kind = 'candidate') = (person_id IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS live_tweets_read_at ON live_tweets (read_at);
CREATE INDEX IF NOT EXISTS live_tweets_person ON live_tweets (person_id, posted_at);

CREATE TABLE IF NOT EXISTS live_tweet_mentions (
    tweet_id  BIGINT NOT NULL REFERENCES live_tweets(tweet_id) ON DELETE CASCADE,
    person_id BIGINT NOT NULL REFERENCES persons(id) ON DELETE CASCADE,
    PRIMARY KEY (tweet_id, person_id)
);
CREATE INDEX IF NOT EXISTS live_tweet_mentions_person ON live_tweet_mentions (person_id);

-- The newest tweet each search has read: the next one starts after it, so no
-- tweet is paid for twice.
CREATE TABLE IF NOT EXISTS live_tweet_marks (
    search   TEXT PRIMARY KEY,
    since_id BIGINT NOT NULL
);

-- What the searches cost, by month: the monthly limit is held against it.
CREATE TABLE IF NOT EXISTS live_tweet_spend (
    month    DATE NOT NULL,
    kind     TEXT NOT NULL,
    requests INT NOT NULL DEFAULT 0,
    tweets   INT NOT NULL DEFAULT 0,
    usd      NUMERIC(10, 4) NOT NULL DEFAULT 0,
    PRIMARY KEY (month, kind)
);

-- +goose Down
DROP TABLE IF EXISTS live_tweet_spend;
DROP TABLE IF EXISTS live_tweet_marks;
DROP TABLE IF EXISTS live_tweet_mentions;
DROP TABLE IF EXISTS live_tweets;
