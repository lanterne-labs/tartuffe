package twitter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

const (
	socialDataURL = "https://api.socialdata.tools"
	// lookupIDsPerCall is how many tweet ids one lookup request takes.
	lookupIDsPerCall = 100
)

// SocialData reads tweets from socialdata.tools, an unofficial service. Such a
// service can close overnight: twitterapi.io, the source before it, did on
// 2026-12-19 and no tweet came in any more.
type SocialData struct{ api apiClient }

// NewSocialDataFromEnv is the client of SOCIALDATA_API_KEY.
func NewSocialDataFromEnv() (*SocialData, error) {
	key := os.Getenv("SOCIALDATA_API_KEY")
	if key == "" {
		return nil, errors.New("SOCIALDATA_API_KEY environment variable not set")
	}
	return &SocialData{api: newAPIClient("SocialData", key, socialDataURL)}, nil
}

type socialDataTweet struct {
	ID        string `json:"id_str"`
	CreatedAt string `json:"tweet_created_at"`
	FullText  string `json:"full_text"`
	Text      string `json:"text"`
	Lang      string `json:"lang"`
	User      struct {
		ScreenName string `json:"screen_name"`
		Name       string `json:"name"`
	} `json:"user"`
	ReplyTo   *string         `json:"in_reply_to_status_id_str"`
	Retweeted json.RawMessage `json:"retweeted_status"`
	Quoted    *struct {
		FullText string `json:"full_text"`
		User     struct {
			ScreenName string `json:"screen_name"`
		} `json:"user"`
	} `json:"quoted_status"`
	Views int `json:"views_count"`
	Likes int `json:"favorite_count"`
}

func (t socialDataTweet) tweet() Tweet {
	text := t.FullText
	if text == "" {
		text = t.Text
	}
	return Tweet{ID: t.ID, Text: text, AuthorHandle: t.User.ScreenName, AuthorName: t.User.Name,
		URL: tweetURL(t.User.ScreenName, t.ID), Lang: t.Lang, CreatedAt: parseTweetTime(t.CreatedAt),
		IsRetweet: present(t.Retweeted), IsReply: t.ReplyTo != nil && *t.ReplyTo != "", Views: t.Views, Likes: t.Likes}
}

// FetchTweets implements TweetFetcher.
func (s *SocialData) FetchTweets(ctx context.Context, query string, opts FetchOptions) ([]Tweet, error) {
	return searchAll(ctx, s.api.name, query, opts, func(ctx context.Context, query, cursor string) (searchPage, error) {
		found, next, err := s.searchOnce(ctx, query, cursor)
		if err != nil {
			return searchPage{}, err
		}
		page := searchPage{next: next}
		for _, t := range found {
			page.tweets = append(page.tweets, t.tweet())
		}
		return page, nil
	})
}

// searchOnce reads one page of a search, newest tweet first, and the cursor
// of the next one. A tweet that cannot be read fails the page.
func (s *SocialData) searchOnce(ctx context.Context, query, cursor string) ([]socialDataTweet, string, error) {
	raw, next, err := s.searchRaw(ctx, query, cursor)
	if err != nil {
		return nil, "", err
	}
	tweets := make([]socialDataTweet, len(raw))
	for i, r := range raw {
		if tweets[i], err = s.decode(r); err != nil {
			return nil, "", err
		}
	}
	return tweets, next, nil
}

func (s *SocialData) decode(raw json.RawMessage) (socialDataTweet, error) {
	var t socialDataTweet
	if err := json.Unmarshal(raw, &t); err != nil {
		return t, fmt.Errorf("%s: failed to decode a tweet: %w", s.api.name, err)
	}
	if t.ID == "" {
		return t, &AnswerError{Service: s.api.name, Missing: "id_str"}
	}
	return t, nil
}

// searchRaw is searchOnce with the tweets as they came.
func (s *SocialData) searchRaw(ctx context.Context, query, cursor string) ([]json.RawMessage, string, error) {
	params := url.Values{"query": {query}, "type": {"Latest"}}
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	var answer struct {
		Tweets []json.RawMessage `json:"tweets"`
		Next   string            `json:"next_cursor"`
	}
	if err := s.api.call(ctx, http.MethodGet, "/twitter/search?"+params.Encode(), nil, &answer); err != nil {
		return nil, "", err
	}
	if answer.Tweets == nil {
		return nil, "", &AnswerError{Service: s.api.name, Missing: "tweets"}
	}
	return answer.Tweets, answer.Next, nil
}

// FetchTweetsByIDs implements RedateFetcher, in calls of lookupIDsPerCall ids.
// A deleted or protected tweet is simply absent from the result.
func (s *SocialData) FetchTweetsByIDs(ctx context.Context, ids []string) ([]Tweet, error) {
	var out []Tweet
	for start := 0; start < len(ids); start += lookupIDsPerCall {
		tweets, err := s.lookup(ctx, ids[start:min(start+lookupIDsPerCall, len(ids))])
		if err != nil {
			return out, err
		}
		out = append(out, tweets...)
	}
	return out, nil
}

// lookup is one lookup call.
func (s *SocialData) lookup(ctx context.Context, ids []string) ([]Tweet, error) {
	body := struct {
		IDs []json.Number `json:"ids"`
	}{}
	for _, id := range ids {
		if tweetNumber(id) == 0 {
			return nil, fmt.Errorf("tweet lookup: %q is not a tweet id", id)
		}
		body.IDs = append(body.IDs, json.Number(id))
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("tweet lookup: %w", err)
	}
	var answer struct {
		Tweets []socialDataTweet `json:"tweets"`
	}
	if err := s.api.call(ctx, http.MethodPost, "/twitter/tweets-by-ids", payload, &answer); err != nil {
		return nil, fmt.Errorf("tweet lookup: %w", err)
	}
	if answer.Tweets == nil {
		return nil, fmt.Errorf("tweet lookup: %w", &AnswerError{Service: s.api.name, Missing: "tweets"})
	}
	out := make([]Tweet, 0, len(answer.Tweets))
	for _, t := range answer.Tweets {
		out = append(out, t.tweet())
	}
	return out, nil
}

// userInfo returns the live profile of a handle; nil when it does not exist.
func (s *SocialData) userInfo(ctx context.Context, handle string) (*userInfo, error) {
	var answer struct {
		ScreenName  string `json:"screen_name"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Verified    bool   `json:"verified"`
		Followers   int    `json:"followers_count"`
	}
	err := s.api.call(ctx, http.MethodGet, "/twitter/user/"+url.PathEscape(handle), nil, &answer)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if answer.ScreenName == "" {
		// An empty profile would confirm a handle nobody saw.
		return nil, &AnswerError{Service: s.api.name, Missing: "screen_name"}
	}
	return &userInfo{Name: answer.Name, Description: answer.Description, IsVerified: answer.Verified, Followers: answer.Followers}, nil
}

// tweetNumber is a tweet id as a number; 0 when it is not one.
func tweetNumber(id string) uint64 {
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// tweetURL is the address of a tweet, the form the stored documents have.
func tweetURL(handle, id string) string {
	if handle == "" || id == "" {
		return ""
	}
	return "https://x.com/" + handle + "/status/" + id
}

// present reports whether an optional JSON object was given.
func present(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

// parseTweetTime reads the date of a tweet; nil when it has no known form.
func parseTweetTime(s string) *time.Time {
	for _, layout := range []string{time.RFC3339, time.RubyDate} {
		if at, err := time.Parse(layout, s); err == nil {
			return &at
		}
	}
	return nil
}
