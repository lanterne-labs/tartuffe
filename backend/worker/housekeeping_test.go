package worker

import (
	"context"
	"testing"
	"time"

	"digital-mirror/backend/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHousekeepingDue: the feed is due once a day after the feed hour; the
// maintenance pass is due after facts were added, on the first pass, and at
// least every MaintenanceEvery; the next pass judges what changed after the
// start of the last one.
func TestHousekeepingDue(t *testing.T) {
	storer := testStorer(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, "DELETE FROM job_metrics WHERE job_type IN ($1, $2)", feedJob, maintenanceJob)
	require.NoError(t, err)
	clock := time.Date(2026, 10, 18, 2, 30, 0, 0, time.UTC)
	h := &Housekeeping{Storer: storer, MaintenanceEvery: 6 * time.Hour, FeedHourUTC: 3, Now: func() time.Time { return clock }}
	// A job metric recorded at a time of the mocked clock.
	record := func(job, metric string, value float64, at time.Time) {
		_, err := storer.Pool().Exec(ctx, "INSERT INTO job_metrics (job_type, target, metric, value, created_at) VALUES ($1, '', $2, $3, $4)", job, metric, value, at)
		require.NoError(t, err)
	}

	due, err := h.feedDue(ctx)
	require.NoError(t, err)
	assert.True(t, due, "no feed ran yet")
	record(feedJob, "facts", 1, time.Date(2026, 10, 17, 10, 0, 0, 0, time.UTC))
	due, err = h.feedDue(ctx)
	require.NoError(t, err)
	assert.False(t, due, "the feed of the day (yesterday 03:00 to today 03:00) ran")
	min, err := h.MinPriority(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, min, "no feed due or running: the backfills are claimed")
	h.feeding.Store(true)
	min, err = h.MinPriority(ctx)
	require.NoError(t, err)
	assert.Equal(t, watchPriority, min, "the feed runs: the backfills wait")
	h.feeding.Store(false)
	clock = clock.Add(time.Hour) // 03:30: a new feed day
	due, err = h.feedDue(ctx)
	require.NoError(t, err)
	assert.True(t, due, "the feed hour passed since the last feed")
	min, err = h.MinPriority(ctx)
	require.NoError(t, err)
	assert.Equal(t, watchPriority, min, "the feed is due: the backfills wait for it")

	due, since, err := h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.True(t, due, "the first pass is due")
	assert.True(t, since.IsZero(), "the first pass judges everything")
	// A pass of 10 min ends now.
	record(maintenanceJob, "duration_seconds", 600, clock)
	due, since, err = h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.False(t, due, "nothing changed since the pass")
	assert.Equal(t, clock.Add(-10*time.Minute), since.UTC(), "the next pass judges what changed after the start of the last one")
	h.FactsAdded(0)
	due, _, err = h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.False(t, due, "a task without facts changes nothing")
	h.FactsAdded(3)
	due, _, err = h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.True(t, due, "facts were added")
	h.dirty.Store(false)
	clock = clock.Add(7 * time.Hour)
	due, _, err = h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.True(t, due, "MaintenanceEvery passed")

	// A pass over what changed after a day, cut at detectBudget.
	from := clock.Add(-24 * time.Hour).Truncate(time.Second)
	record(maintenanceJob, "duration_seconds", 600, clock)
	record(maintenanceJob, "cut_since_unix", float64(from.Unix()), clock)
	due, since, err = h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.True(t, due, "a cut pass is followed by the next one")
	assert.Equal(t, from, since.UTC(), "the next pass goes on over what the cut one was judging")
	// A cut pass over everyone.
	clock = clock.Add(time.Hour)
	record(maintenanceJob, "duration_seconds", 600, clock)
	record(maintenanceJob, "cut_since_unix", 0, clock)
	due, since, err = h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.True(t, due)
	assert.True(t, since.IsZero(), "the next pass goes on over everyone")
	// The pass that ends the detection records no cut.
	clock = clock.Add(time.Hour)
	record(maintenanceJob, "duration_seconds", 600, clock)
	due, since, err = h.maintenanceDue(ctx)
	require.NoError(t, err)
	assert.False(t, due, "the detection ended")
	assert.Equal(t, clock.Add(-10*time.Minute), since.UTC())
}

// fakeIdle records the idle calls and the facts reported.
type fakeIdle struct {
	calls int
	facts int
	done  chan struct{}
}

func (f *fakeIdle) Idle(context.Context) error {
	f.calls++
	if f.calls == 1 {
		close(f.done)
	}
	return nil
}

func (f *fakeIdle) FactsAdded(n int) { f.facts += n }

func (f *fakeIdle) Beside(context.Context) error { return nil }

func (f *fakeIdle) MinPriority(context.Context) (int, error) { return 0, nil }

func (f *fakeIdle) Urgent(context.Context) (bool, error) { return false, nil }

// TestWorkerIdleRunsTheHousekeeping: the worker tells the housekeeping about
// the facts of a done task and runs it when no task is pending.
func TestWorkerIdleRunsTheHousekeeping(t *testing.T) {
	storer := testStorer(t)
	ctx := context.Background()
	_, err := storer.Pool().Exec(ctx, "TRUNCATE collection_tasks")
	require.NoError(t, err)
	person, err := storer.FindOrInsertPersonWithType(ctx, "worker person", "human")
	require.NoError(t, err)
	day := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	_, err = storer.AddCollectionTasks(ctx, []storage.NewCollectionTask{{PersonID: person, Plugin: "ok", Since: day, Until: day.AddDate(0, 0, 3)}})
	require.NoError(t, err)
	runner := &fakeRunner{want: 1, done: make(chan struct{}), script: map[string]func(storage.CollectionTask) (Outcome, error){
		"ok": func(storage.CollectionTask) (Outcome, error) { return Outcome{Items: 2, Facts: 7, Covered: true}, nil },
	}}
	idle := &fakeIdle{done: make(chan struct{})}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	errc := make(chan error, 1)
	opts := Options{Poll: 20 * time.Millisecond, Lease: time.Minute, MaxAttempts: 1, Backoff: time.Hour, MaxLLMWait: time.Second}
	go func() { errc <- Run(runCtx, storer, runner, idle, opts) }()
	select {
	case <-idle.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the housekeeping did not run")
	}
	stop()
	require.ErrorIs(t, <-errc, context.Canceled)
	assert.Len(t, runner.ran, 1, "the task ran before the housekeeping")
	assert.Equal(t, 7, idle.facts, "the facts of the done task were reported")
}

// A pass the LLM left within seconds did nothing: it is not a pass the tasks
// wait a MaintenanceEvery after (2026-11-18 to 11-21: every pass was cut
// within 100 seconds and none worked for four days).
func TestPassWorked(t *testing.T) {
	assert.False(t, passWorked(90*time.Millisecond), "cut at its first call")
	assert.False(t, passWorked(100*time.Second), "cut within two minutes")
	assert.True(t, passWorked(minPassWork), "worked for minPassWork")
	assert.True(t, passWorked(2*time.Hour), "a pass of two hours cut by the limit")
}

func TestWatchDays(t *testing.T) {
	day := func(s string) time.Time {
		d, err := time.Parse("2006-01-02", s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	at := func(s string) *time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return &v
	}
	now := *at("2026-12-01T19:37:00Z")
	cases := []struct {
		name string
		last *time.Time
		want []time.Time
	}{
		{"no feed recorded: the day before", nil, []time.Time{day("2026-11-30")}},
		{"a feed the day before: the day before only", at("2026-11-30T03:20:00Z"), []time.Time{day("2026-11-30")}},
		{"a feed earlier today (a second attempt): the day before only", at("2026-12-01T03:20:00Z"), []time.Time{day("2026-11-30")}},
		// The feeds of 2026-11-28 to 30 did not run: 27, 28 and 29 November were never asked for.
		{"no feed for four days: each day since the last feed", at("2026-11-27T04:16:42Z"),
			[]time.Time{day("2026-11-27"), day("2026-11-28"), day("2026-11-29"), day("2026-11-30")}},
		{"a long stop: watchCatchUp days at most", at("2026-10-01T03:00:00Z"), nil},
	}
	for _, c := range cases {
		got := watchDays(now, c.last)
		if c.want == nil {
			if len(got) != watchCatchUp || !got[0].Equal(day("2026-11-17")) || !got[len(got)-1].Equal(day("2026-11-30")) {
				t.Errorf("%s: got %d days from %v to %v", c.name, len(got), got[0], got[len(got)-1])
			}
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if !got[i].Equal(c.want[i]) {
				t.Errorf("%s: day %d is %v, want %v", c.name, i, got[i], c.want[i])
			}
		}
	}
}
