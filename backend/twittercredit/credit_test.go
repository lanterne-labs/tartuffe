package twittercredit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"digital-mirror/backend/search"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// account is an Account whose API answers status and body, and counts the calls.
func account(t *testing.T, status int, body string) (*Account, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Account{key: "k", url: srv.URL, client: srv.Client(), now: time.Now}, &calls
}

// TestUSD: the credits of the account in dollars, read once a minute.
func TestUSD(t *testing.T) {
	a, calls := account(t, 200, `{"balance_usd":1.05791}`)
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }

	usd, err := a.USD(context.Background())
	require.NoError(t, err)
	assert.InDelta(t, 1.05791, usd, 1e-9)
	_, err = a.USD(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, *calls, "a reading is reused for a minute")

	now = now.Add(2 * time.Minute)
	_, err = a.USD(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, *calls)
}

// TestUSDFails: a refused request, and an answer without the credits, are a
// BalanceError, never a credit of 0.
func TestUSDFails(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"refused":    {401, `{"error":"Unauthorized"}`},
		"no credits": {200, `{"status":"ok"}`},
		"not JSON":   {200, `<html>`},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := account(t, c.status, c.body)
			_, err := a.USD(context.Background())
			var be *BalanceError
			require.ErrorAs(t, err, &be)
			assert.Equal(t, c.status, be.Status)
		})
	}
}

// TestBackfill: a backfill waits under the reserve, as a search quota; it
// runs above it, without a reserve, and when the credit cannot be read.
func TestBackfill(t *testing.T) {
	ctx := context.Background()
	low, _ := account(t, 200, `{"balance_usd":1.00791}`)
	err := (&Reserve{Account: low, USD: 2}).Backfill(ctx)
	var re *ReserveError
	require.ErrorAs(t, err, &re)
	assert.InDelta(t, 1.00791, re.USD, 1e-9)
	assert.True(t, errors.Is(err, search.ErrQuota), "the worker puts the task back as for a quota")

	require.NoError(t, (&Reserve{Account: low, USD: 1}).Backfill(ctx))
	require.NoError(t, (&Reserve{Account: low, USD: 0}).Backfill(ctx), "0: no reserve")
	var none *Reserve
	require.NoError(t, none.Backfill(ctx), "no key: no reserve")

	down, _ := account(t, 500, `oops`)
	require.NoError(t, (&Reserve{Account: down, USD: 2}).Backfill(ctx), "the 402 of the API still stops a backfill")
}

// TestAttention: the digest speaks when backfills wait for credit, or when
// the daily watch itself is short; else it says nothing.
func TestAttention(t *testing.T) {
	ctx := context.Background()
	mid, _ := account(t, 200, `{"balance_usd":1.00791}`)
	r := &Reserve{Account: mid, USD: 2, LowUSD: 0.3}
	line, err := r.Attention(ctx, 0)
	require.NoError(t, err)
	assert.Empty(t, line, "under the reserve with nothing waiting: the watch has months left")
	line, err = r.Attention(ctx, 12)
	require.NoError(t, err)
	assert.Equal(t, "12 collecte(s) Twitter attendent du crédit SocialData (1,01 $ restants, réserve 2,00 $)", line)

	short, _ := account(t, 200, `{"balance_usd":0.25}`)
	line, err = (&Reserve{Account: short, USD: 2, LowUSD: 0.3}).Attention(ctx, 0)
	require.NoError(t, err)
	assert.Equal(t, "crédit SocialData presque épuisé : 0,25 $", line)

	rich, _ := account(t, 200, `{"balance_usd":9}`)
	line, err = (&Reserve{Account: rich, USD: 2, LowUSD: 0.3}).Attention(ctx, 40)
	require.NoError(t, err)
	assert.Empty(t, line)

	down, _ := account(t, 500, `oops`)
	line, err = (&Reserve{Account: down, USD: 2, LowUSD: 0.3}).Attention(ctx, 1)
	require.NoError(t, err)
	assert.Contains(t, line, "n'a pas pu être lu", "a service that is down is not silent")

	closed, _ := account(t, 410, `{"error":"service_discontinued"}`)
	line, err = (&Reserve{Account: closed, USD: 2, LowUSD: 0.3}).Attention(ctx, 0)
	require.NoError(t, err)
	assert.Equal(t, "la source de tweets SocialData nous refuse (statut 410)", line)
}
