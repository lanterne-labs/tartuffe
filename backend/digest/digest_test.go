package digest

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeStore struct {
	counts  Counts
	since   time.Time
	jobs    map[string]time.Time
	last    time.Time
	ballots int
	sent    bool
}

func (f *fakeStore) DigestCounts(_ context.Context, since time.Time) (Counts, error) {
	f.since = since
	return f.counts, nil
}
func (f *fakeStore) LastJobAt(_ context.Context, job string) (time.Time, bool, error) {
	at, ok := f.jobs[job]
	return at, ok, nil
}
func (f *fakeStore) LastDigest(context.Context) (time.Time, int, bool, error) {
	return f.last, f.ballots, f.sent, nil
}
func (f *fakeStore) RecordDigest(_ context.Context, _ Counts, ballots int) error {
	f.sent, f.ballots = true, ballots
	return nil
}

// TestDigest: one message a day at its time, four lines; the vote line gives
// the ballots and those since the last digest; the last line says what
// needs a person, or that nothing does.
func TestDigest(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/Paris")
	now := time.Date(2026, 11, 14, 7, 59, 0, 0, zone)
	store := &fakeStore{counts: Counts{Facts: 1240, Contradictions: 3},
		jobs: map[string]time.Time{"maintenance": now.Add(-20 * time.Hour), "feed": now.Add(-2 * time.Hour)}}
	var sent []string
	ballots := 14
	errs := &ErrorCounter{}
	d := &Digest{Store: store, Hour: 8, Zone: zone, MaintenanceEvery: 24 * time.Hour, Errors: errs,
		Send:    func(_ context.Context, m string) error { sent = append(sent, m); return nil },
		Ballots: func(context.Context) (int, bool, error) { return ballots, true, nil },
		Now:     func() time.Time { return now }}
	ctx := context.Background()

	require.NoError(t, d.Tick(ctx))
	assert.Empty(t, sent, "not before its time")
	now = now.Add(2 * time.Minute)
	require.NoError(t, d.Tick(ctx))
	require.Len(t, sent, 1)
	assert.Equal(t, "📋 <b>Bilan du 14/11</b>\nFaits : +1240\nContradictions : +3\nVote : 14 bulletins (+0)\n✅ Rien d'urgent", sent[0])
	assert.Equal(t, now.Add(-24*time.Hour), store.since, "the first digest covers a day")
	store.last = now
	require.NoError(t, d.Tick(ctx))
	assert.Len(t, sent, 1, "once a day")

	// The next day: two more ballots, and things to look at.
	now = now.Add(24 * time.Hour)
	ballots = 16
	store.counts = Counts{Facts: 10, FailedTasks: 2}
	store.jobs["maintenance"] = now.Add(-50 * time.Hour)
	store.jobs["feed"] = now.Add(-26 * time.Hour)
	logger := zerolog.New(io.Discard).Hook(errs)
	for i := 0; i < ErrorsWorthALook; i++ {
		logger.Error().Msg("x")
	}
	logger.Warn().Msg("not an error")
	require.NoError(t, d.Tick(ctx))
	require.Len(t, sent, 2)
	assert.Contains(t, sent[1], "Vote : 16 bulletins (+2)\n")
	assert.Contains(t, sent[1], "⚠️ À regarder : maintenance bloquée depuis 50 h ; le flux du jour n'a pas tourné ; 2 collecte(s) en échec ; 50 erreurs dans les logs")
	assert.Equal(t, store.last, store.since, "it covers the time since the last digest")
	assert.Equal(t, 0, errs.Count(), "the count starts again")
}

// TestDigestSeatsOut: a day the LLM was out (every seat at its limit) is not
// a thing to look at when it brought facts: the late feed, the late pass and
// the errors logged meanwhile are not listed. A day that brought nothing
// says why. A feed that runs at the digest is said to run.
func TestDigestSeatsOut(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/Paris")
	now := time.Date(2026, 11, 18, 8, 0, 10, 0, zone)
	store := &fakeStore{counts: Counts{Facts: 3846, Contradictions: 8},
		jobs: map[string]time.Time{"maintenance": now.Add(-60 * time.Hour), "feed": now.Add(-10 * time.Hour)}}
	out := true
	errs := &ErrorCounter{LLMOut: func() bool { return out }}
	var sent []string
	feeding := false
	d := &Digest{Store: store, Hour: 8, Zone: zone, MaintenanceEvery: 24 * time.Hour, Errors: errs,
		FeedRunning: func() bool { return feeding },
		Send:        func(_ context.Context, m string) error { sent = append(sent, m); return nil },
		Now:         func() time.Time { return now }}
	ctx := context.Background()
	logger := zerolog.New(io.Discard).Hook(errs)

	// 713 errors while no seat served, and the seats are back at the digest.
	for i := 0; i < 713; i++ {
		logger.Error().Msg("LLM unavailable")
	}
	out = false
	require.NoError(t, d.Tick(ctx))
	require.Len(t, sent, 1)
	assert.Contains(t, sent[0], "Faits : +3846\n")
	assert.Contains(t, sent[0], "✅ Rien d'urgent")

	// The next day nothing came and the seats are out: one line says why.
	now = now.Add(24 * time.Hour)
	store.last, out = now.Add(-24*time.Hour), true
	store.counts = Counts{}
	require.NoError(t, d.Tick(ctx))
	require.Len(t, sent, 2)
	assert.Contains(t, sent[1], "⚠️ À regarder : rien de neuf : les sièges Claude sont à leur limite")
	assert.NotContains(t, sent[1], "flux")

	// The seats serve, the feed of the day has not ended but runs.
	now = now.Add(24 * time.Hour)
	store.last, out, feeding = now.Add(-24*time.Hour), false, true
	store.counts = Counts{Facts: 12}
	store.jobs["maintenance"] = now.Add(-2 * time.Hour)
	require.NoError(t, d.Tick(ctx))
	require.Len(t, sent, 3)
	assert.Contains(t, sent[2], "⚠️ À regarder : le flux du jour tourne encore")
}

// TestDigestMore: a module adds its line to what needs a person; a module
// with nothing to say, or one that fails, adds none and the digest still goes.
func TestDigestMore(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/Paris")
	now := time.Date(2026, 12, 14, 8, 1, 0, 0, zone)
	store := &fakeStore{counts: Counts{Facts: 5}}
	var sent []string
	d := &Digest{Store: store, Hour: 8, Zone: zone,
		Send: func(_ context.Context, m string) error { sent = append(sent, m); return nil },
		Now:  func() time.Time { return now },
		More: []func(context.Context) (string, error){
			func(context.Context) (string, error) { return "", nil },
			func(context.Context) (string, error) { return "", errors.New("the account did not answer") },
			func(context.Context) (string, error) { return "12 collecte(s) Twitter attendent du crédit", nil },
		}}
	require.NoError(t, d.Tick(context.Background()))
	require.Len(t, sent, 1)
	assert.Contains(t, sent[0], "⚠️ À regarder : 12 collecte(s) Twitter attendent du crédit")
	assert.NotContains(t, sent[0], "did not answer", "the digest never prints an error")
}
