// Package twittercredit reads the prepaid credit of the SocialData account
// and keeps a reserve of it. The account pays the daily watch of the
// candidates' tweets, the backfills and the searches of other tools that use
// the same key: on 2026-12-12, on twitterapi.io, a backfill of 105 000 tweets emptied it, and
// every search was refused (402) until someone added credit. A backfill now
// waits once the credit is at the reserve, and the daily digest says so.
package twittercredit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"digital-mirror/backend/search"

	"github.com/rs/zerolog/log"
)

const (
	infoURL = "https://api.socialdata.tools/user/balance"
	// DefaultReserveUSD is the credit a backfill leaves in the account: at
	// 0.0002 USD a tweet, 10 000 tweets, two months or more of the daily watch.
	DefaultReserveUSD = 2.0
	// DefaultLowUSD is the credit under which the daily watch itself has two
	// weeks left: the digest asks for credit whatever is pending.
	DefaultLowUSD = 0.3
	// freshFor is how long a reading of the credit is reused: a backfill
	// claims hundreds of tasks in a row.
	freshFor = time.Minute
)

// BalanceError is a reading of the credit that failed: Status is the answer
// of the API (0: no answer), Err the cause.
type BalanceError struct {
	Status int
	Err    error
}

func (e *BalanceError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("SocialData credit: status %d: %v", e.Status, e.Err)
	}
	return fmt.Sprintf("SocialData credit: %v", e.Err)
}

func (e *BalanceError) Unwrap() error { return e.Err }

// ReserveError is a backfill that waits: the credit is at the reserve. It is
// a search quota (search.ErrQuota): the worker puts the task back and goes on
// with the tasks of the other plugins.
type ReserveError struct {
	USD, ReserveUSD float64
}

func (e *ReserveError) Error() string {
	return fmt.Sprintf("SocialData credit at its reserve: %.2f USD left, %.2f USD kept for the daily watch", e.USD, e.ReserveUSD)
}

func (e *ReserveError) Unwrap() error { return search.ErrQuota }

// Account is the SocialData account of one API key.
type Account struct {
	key    string
	url    string
	client *http.Client
	now    func() time.Time

	mu  sync.Mutex
	at  time.Time
	usd float64
}

// FromEnv is the account of SOCIALDATA_API_KEY; nil when it is not set.
func FromEnv() *Account {
	key := os.Getenv("SOCIALDATA_API_KEY")
	if key == "" {
		return nil
	}
	return &Account{key: key, url: infoURL, client: &http.Client{Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, now: time.Now}
}

// USD is the credit left, in dollars. A reading is reused for a minute.
func (a *Account) USD(ctx context.Context) (float64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.at.IsZero() && a.now().Sub(a.at) < freshFor {
		return a.usd, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url, nil)
	if err != nil {
		return 0, &BalanceError{Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, &BalanceError{Err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return 0, &BalanceError{Status: resp.StatusCode, Err: err}
	}
	if resp.StatusCode != http.StatusOK {
		return 0, &BalanceError{Status: resp.StatusCode, Err: fmt.Errorf("%.200s", body)}
	}
	// The balance is required: an answer without it is not a credit of 0.
	var info struct {
		USD *float64 `json:"balance_usd"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return 0, &BalanceError{Status: resp.StatusCode, Err: err}
	}
	if info.USD == nil {
		return 0, &BalanceError{Status: resp.StatusCode, Err: fmt.Errorf("no balance_usd in %.200s", body)}
	}
	a.usd, a.at = *info.USD, a.now()
	return a.usd, nil
}

// Reserve keeps USD dollars of an account for the daily watch.
type Reserve struct {
	Account *Account
	// USD is the credit a backfill leaves; LowUSD the credit under which the
	// digest asks for more whatever is pending.
	USD, LowUSD float64
}

// ReserveFromEnv is the reserve of the account of SOCIALDATA_API_KEY (nil
// without the key): SOCIALDATA_RESERVE_USD (default 2; 0: no reserve) and
// SOCIALDATA_LOW_USD (default 0.3).
func ReserveFromEnv() *Reserve {
	a := FromEnv()
	if a == nil {
		return nil
	}
	return &Reserve{Account: a, USD: usdEnv("SOCIALDATA_RESERVE_USD", DefaultReserveUSD), LowUSD: usdEnv("SOCIALDATA_LOW_USD", DefaultLowUSD)}
}

func usdEnv(name string, fallback float64) float64 {
	v := os.Getenv(name)
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 {
		log.Warn().Str("name", name).Str("value", v).Float64("default", fallback).Msg("twittercredit: not an amount; the default is used")
		return fallback
	}
	return f
}

// Backfill says whether a backfill may read tweets now: nil, or a
// *ReserveError when the credit is at the reserve. A credit that cannot be
// read lets the backfill run: the API's own refusal (402) still stops it.
func (r *Reserve) Backfill(ctx context.Context) error {
	if r == nil || r.USD <= 0 {
		return nil
	}
	usd, err := r.Account.USD(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("twittercredit: the credit was not read; the backfill runs")
		return nil
	}
	if usd < r.USD {
		return &ReserveError{USD: usd, ReserveUSD: r.USD}
	}
	return nil
}

// Attention is the line of the daily digest: empty while nothing needs a
// person. waiting counts the Twitter backfill tasks that are pending.
func (r *Reserve) Attention(ctx context.Context, waiting int) (string, error) {
	if r == nil {
		return "", nil
	}
	usd, err := r.Account.USD(ctx)
	var refused *BalanceError
	if errors.As(err, &refused) && refused.Status >= 400 && refused.Status < 500 && refused.Status != http.StatusTooManyRequests {
		// The key is refused or the service closed: nobody saw it for nine
		// days when twitterapi.io did.
		return fmt.Sprintf("la source de tweets SocialData nous refuse (statut %d)", refused.Status), nil
	}
	if err != nil {
		log.Warn().Err(err).Msg("twittercredit: the credit was not read")
		return "le crédit SocialData n'a pas pu être lu : la source de tweets ne répond peut-être plus", nil
	}
	switch {
	case usd < r.LowUSD:
		return fmt.Sprintf("crédit SocialData presque épuisé : %s $", amount(usd)), nil
	case usd < r.USD && waiting > 0:
		return fmt.Sprintf("%d collecte(s) Twitter attendent du crédit SocialData (%s $ restants, réserve %s $)", waiting, amount(usd), amount(r.USD)), nil
	}
	return "", nil
}

// amount writes dollars the French way: 1,01.
func amount(usd float64) string {
	s := strconv.FormatFloat(usd, 'f', 2, 64)
	out := []byte(s)
	for i, c := range out {
		if c == '.' {
			out[i] = ','
		}
	}
	return string(out)
}
