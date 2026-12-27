// Package worker runs the collection tasks: `dm collect add` asks for the
// facts of one person over one period from one plugin, and the worker claims
// the tasks one at a time and runs them as soon as it is free. A period a
// plugin has fetched is never fetched again: the plugin's own fetch log skips
// it, and a task closes as done only when the log covers its whole period.
// When no task is pending, the worker does the housekeeping (Housekeeping):
// the daily feed of the plugins with their own source, and the maintenance
// pass that brings the stances, contradictions and translations up to date.
package worker

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"

	"digital-mirror/backend/llm"
	"digital-mirror/backend/metrics"
	"digital-mirror/backend/search"
	"digital-mirror/backend/storage"

	"github.com/rs/zerolog/log"
)

// Options tune the loop.
type Options struct {
	// Poll is the pause when no task is pending.
	Poll time.Duration
	// Lease is the heartbeat age after which a running task is claimed again
	// (its worker died).
	Lease time.Duration
	// MaxAttempts is the number of attempts before a task fails for good.
	MaxAttempts int
	// Backoff is the pause before the retry of a failed attempt, multiplied by
	// the attempts made.
	Backoff time.Duration
	// MaxLLMWait is how long the worker waits for an unavailable LLM before it
	// polls again.
	MaxLLMWait time.Duration
	// Notify sends a message to the operator (Telegram); nil sends nothing.
	// The worker sends one for a task that failed for good and one for a
	// housekeeping failure.
	Notify func(ctx context.Context, msg string) error
	// ExtractionApart reports whether the extraction goes on while the LLM of
	// the housekeeping is unavailable (nil: llm.ExtractionApart).
	ExtractionApart func() bool
}

// Idle is the work of the worker besides the tasks (*Housekeeping), in the
// order of priority: Beside runs the work that goes before every task (the
// feed) at the same time as the tasks; Urgent tells that the work that runs
// alone (the maintenance pass) is due although tasks are pending, and the
// worker then stops claiming, lets the running tasks end and runs Idle; Idle
// runs when no task and no Beside runs. While MinPriority is above 0 (the
// feed is due or runs), the lower tasks are not claimed and Idle does not
// start: the feed goes first, then the urgent work, then the tasks.
type Idle interface {
	// Idle does the work that is due. An error wrapping llm.ErrUnavailable
	// makes the worker wait for the LLM.
	Idle(ctx context.Context) error
	// Beside does the work that is due and runs beside the tasks.
	Beside(ctx context.Context) error
	// Urgent reports whether Idle has work due that goes before the pending
	// tasks.
	Urgent(ctx context.Context) (bool, error)
	// FactsAdded tells that a task added n facts.
	FactsAdded(n int)
	// MinPriority is the lowest priority of the tasks the worker claims now:
	// while the feed is due or runs, the backfills wait and leave the seats
	// to it.
	MinPriority(ctx context.Context) (int, error)
}

// DefaultOptions are the options of `dm worker run`.
var DefaultOptions = Options{
	Poll:        30 * time.Second,
	Lease:       10 * time.Minute,
	MaxAttempts: 3,
	Backoff:     10 * time.Minute,
	MaxLLMWait:  time.Hour,
}

// Outcome is what one attempt of a task collected.
type Outcome struct {
	Items int
	Facts int
	// Covered reports whether the plugin's fetch log covers the whole period
	// after the attempt: the task is done only then.
	Covered bool
	// Details are the per-item failures of the attempt (a search quota, a
	// page that would not scrape).
	Details []string
}

// Runner runs one attempt of a task. PluginRunner is the production one.
type Runner interface {
	Run(ctx context.Context, task storage.CollectionTask) (Outcome, error)
}

// Tasks is the storage the worker needs (*storage.PostgresStorer).
type Tasks interface {
	ClaimCollectionTask(ctx context.Context, lease time.Duration, minPriority int) (*storage.CollectionTask, error)
	HeartbeatCollectionTask(ctx context.Context, id int64) (running bool, err error)
	FinishCollectionTask(ctx context.Context, id int64, status, lastError string, items, facts int) error
	ReleaseCollectionTask(ctx context.Context, id int64, lastError string, notBefore time.Time, items, facts int, countAttempt bool) error
}

// Validate checks the options.
func (o Options) Validate() error {
	if o.Poll <= 0 || o.Lease <= 0 || o.MaxAttempts <= 0 || o.Backoff < 0 || o.MaxLLMWait <= 0 {
		return fmt.Errorf("worker options: poll, lease, max attempts and LLM wait must be positive, backoff zero or more (got %+v)", o)
	}
	return nil
}

// Run claims and runs tasks until ctx ends, and returns ctx.Err(). It runs as
// many tasks at once as the LLM endpoint serves (llm.Concurrency(): one on the
// local GPU box): a task spends most of its time on LLM calls made one after
// the other (the facts of one person go in order), so the tasks of different
// persons fill the endpoint together. The tasks the worker is on when ctx ends
// go back to pending at once. When no task is pending and none runs, idle
// does the housekeeping (nil: none).
func Run(ctx context.Context, tasks Tasks, runner Runner, idle Idle, opts Options) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	lanes := llm.Concurrency()
	log.Info().Dur("poll", opts.Poll).Dur("lease", opts.Lease).Int("tasks_at_once", lanes).Msg("Worker started")
	done := make(chan error, lanes)
	running := 0
	// The work beside the tasks (the feed): one at a time, looked at every poll.
	besideDone := make(chan error, 1)
	besideRunning := false
	var besideNext, urgentNext time.Time
	// draining: the work that runs alone is due; no claim until it ran.
	draining := false
	// The tasks running when Run returns finish their bookkeeping first.
	defer func() {
		for ; running > 0; running-- {
			<-done
		}
		if besideRunning {
			<-besideDone
		}
	}()
	// The housekeeping needs the LLM of the judges. When the extraction has its
	// own (llm.ExtractionApart), an outage of the first holds the housekeeping
	// until idleNext, not the tasks; and the feed, when it is the one held,
	// does not hold the lower tasks.
	apart := opts.ExtractionApart
	if apart == nil {
		apart = llm.ExtractionApart
	}
	var idleNext time.Time
	besideHeld := false
	quickRefails := 0
	// settle applies the outcome of a task or a housekeeping to the loop: it
	// returns how long to wait before the next claim.
	settle := func(err error, task bool) time.Duration {
		if errors.Is(err, errRecovered) {
			quickRefails++
			if quickRefails < maxQuickRefails {
				return 0 // the LLM is back: the same work at once
			}
			// Work that keeps failing as unavailable while the LLM answers is
			// not run again at every poll.
			log.Error().Int("refails", quickRefails).Msg("Worker: the LLM answers but the work keeps failing as unavailable; pausing")
			quickRefails = 0
			return opts.Backoff
		}
		if err == nil {
			quickRefails = 0
			if task {
				return 0 // the next task at once
			}
		}
		var far *farResetError
		switch {
		case errors.Is(err, errIdleFailed):
			return opts.Backoff
		case errors.As(err, &far):
			// The work waits for the reset; the tasks need the LLM too.
			return max(time.Until(far.at), opts.Poll)
		}
		return opts.Poll
	}
	var resume time.Time // no claim before it
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// minPriority above 0 means the feed is due or runs: it goes first,
		// so no backfill is claimed and no maintenance starts until it ended.
		minPriority := 0
		if idle != nil {
			now := time.Now()
			// The feed starts even while the maintenance waits for the
			// running tasks: the pass waits for the feed's end, never the
			// feed for the pass (2026-10-26: the feed cut by the seat limit
			// waited behind 16 backfills and the pass).
			if !besideRunning && !now.Before(besideNext) {
				besideRunning = true
				besideHeld = false
				go func() { besideDone <- runHousekeeping(ctx, idle.Beside, opts, apart()) }()
			}
			var err error
			if minPriority, err = idle.MinPriority(ctx); err != nil {
				log.Error().Err(err).Msg("Worker: checking the feed failed; the backfills are claimed")
			}
			if besideHeld {
				minPriority = 0
			}
			// The urgent work goes before the backfills: checked before the
			// lanes fill, so that free lanes (after the feed, at a start) do
			// not take tasks the pass then waits hours for.
			if !draining && minPriority == 0 && !now.Before(urgentNext) && !now.Before(idleNext) {
				urgentNext = now.Add(opts.Poll)
				urgent, err := idle.Urgent(ctx)
				if err != nil {
					log.Error().Err(err).Msg("Worker: checking the housekeeping failed")
				} else if urgent {
					draining = true
					log.Info().Int("running", running).Msg("Worker: the maintenance is due; no claim until the running tasks end and it ran")
				}
			}
		}
		// Fill the free lanes.
		for !draining && running < lanes && !time.Now().Before(resume) {
			task, err := tasks.ClaimCollectionTask(ctx, opts.Lease, minPriority)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				log.Error().Err(err).Msg("Worker: claiming a task failed; retrying after the poll pause")
				resume = time.Now().Add(opts.Poll)
				break
			}
			if task == nil {
				break
			}
			running++
			go func(task storage.CollectionTask) {
				err := runOne(ctx, tasks, runner, idle, opts, task)
				if err != nil && !errors.Is(err, errWaited) && !errors.Is(err, errRecovered) && ctx.Err() == nil {
					log.Error().Err(err).Int64("task", task.ID).Msg("Worker: recording the attempt failed; the lease of the task expires")
				}
				done <- err
			}(*task)
		}
		var wait time.Duration
		switch {
		case running > 0:
			// A lane frees, or the poll looks for tasks added meanwhile.
			wait = opts.Poll
			if d := time.Until(resume); d > 0 {
				wait = d
			}
		case time.Now().Before(resume):
			wait = time.Until(resume)
		case besideRunning || minPriority > 0:
			// The work that runs alone waits for the end of the feed, or
			// for a due feed to start.
			wait = opts.Poll
		case idle != nil && !time.Now().Before(idleNext):
			draining = false
			err := runHousekeeping(ctx, idle.Idle, opts, apart())
			var held *heldError
			if errors.As(err, &held) {
				idleNext = held.at
				continue
			}
			resume = time.Now().Add(settle(err, false))
			continue
		default:
			wait = opts.Poll
		}
		select {
		case err := <-done:
			running--
			if pause := settle(err, true); pause > 0 {
				resume = time.Now().Add(pause)
			}
		case err := <-besideDone:
			besideRunning = false
			besideNext = time.Now().Add(opts.Poll)
			var far *farResetError
			var held *heldError
			switch {
			case errors.As(err, &held):
				besideNext, besideHeld = held.at, true
			case errors.Is(err, errIdleFailed):
				besideNext = time.Now().Add(opts.Backoff)
			case errors.As(err, &far):
				besideNext = far.at
			}
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// errIdleFailed marks a housekeeping that failed for another reason than an
// unavailable LLM: the loop pauses for the backoff before the next claim.
var errIdleFailed = errors.New("the housekeeping failed")

// runHousekeeping does the housekeeping work. An unavailable LLM makes the
// worker wait as for a task, or, when the extraction runs apart, only holds
// the housekeeping (heldError); another failure is logged and sent to the
// operator.
func runHousekeeping(ctx context.Context, work func(context.Context) error, opts Options, apart bool) error {
	err := work(ctx)
	switch {
	case err == nil || ctx.Err() != nil:
		return nil
	case errors.Is(err, llm.ErrUnavailable):
		until := time.Now().Add(opts.MaxLLMWait)
		var ue *llm.UnavailableError
		if apart {
			at := time.Now().Add(minHold)
			if errors.As(err, &ue) && ue.RetryAt.After(at) {
				at = ue.RetryAt
			}
			log.Warn().Err(err).Time("retry_at", at).Msg("Worker: LLM unavailable; the housekeeping waits, the extraction goes on")
			return &heldError{at: at}
		}
		if errors.As(err, &ue) && ue.RetryAt.After(until) {
			// A reset too far away to wait for: the work is tried again at
			// the reset, not at every poll (2026-10-27: the feed, cut by the
			// seats at their limit for 80 min and the API at its day cap,
			// re-downloaded and re-parsed the votes every minute until then).
			log.Warn().Err(err).Time("retry_at", ue.RetryAt).Msg("Worker: LLM unavailable until its reset; the housekeeping waits for it")
			return &farResetError{at: ue.RetryAt}
		}
		log.Warn().Err(err).Msg("Worker: LLM unavailable during the housekeeping; waiting")
		if back, _ := llm.WaitForEndpoint(ctx, err, until); back {
			return errRecovered
		}
		return errWaited
	}
	log.Error().Err(err).Msg("Worker: housekeeping failed")
	notify(ctx, opts, "❌ <b>Worker housekeeping failed</b>\n"+html.EscapeString(err.Error()))
	return fmt.Errorf("%w: %w", errIdleFailed, err)
}

// farResetError marks a housekeeping that stopped on an unavailable LLM
// whose reset is after the end of the wait (MaxLLMWait): the loop tries the
// work again at the reset, as a task in the same case waits for it. It is an
// errWaited for the callers that only tell a wait from a failure.
type farResetError struct{ at time.Time }

func (e *farResetError) Error() string {
	return "waited for the LLM: its reset is at " + e.at.UTC().Format(time.RFC3339)
}

func (e *farResetError) Is(target error) bool { return target == errWaited }

// minHold is the shortest wait of a held housekeeping. Each try of the
// maintenance lets the running tasks end first: a reset said to be minutes
// away, or not known, must not stop the lanes that often.
const minHold = 30 * time.Minute

// heldError marks a housekeeping that stopped on an unavailable LLM the
// extraction does not need: it is tried again at at, and the tasks go on.
type heldError struct{ at time.Time }

func (e *heldError) Error() string {
	return "the housekeeping waits for the LLM until " + e.at.UTC().Format(time.RFC3339)
}

// notify sends msg to the operator when opts.Notify is set.
func notify(ctx context.Context, opts Options, msg string) {
	if opts.Notify == nil {
		return
	}
	if err := opts.Notify(context.WithoutCancel(ctx), msg); err != nil {
		log.Error().Err(err).Msg("Worker: sending the notification failed")
	}
}

// errWaited marks an attempt that stopped on an unavailable LLM and whose
// wait ended without the LLM back: the caller pauses before the next claim.
var errWaited = errors.New("waited for the LLM")

// errRecovered marks an attempt that stopped on an unavailable LLM, and the
// LLM answered the probe at once: the work is tried again. Many in a row mean
// one request that keeps failing on an endpoint that answers every probe
// (maxQuickRefails).
var errRecovered = errors.New("the LLM answers again")

// maxQuickRefails caps how many times in a row the work is tried again after
// an outage the LLM "recovered" from on the first probe: beyond it, the loop
// pauses for the backoff, so one request that keeps failing as unavailable
// does not run the same work without end.
const maxQuickRefails = 2

// runOne runs one attempt of task and records its outcome. It returns an
// error when the loop must pause before the next claim.
func runOne(ctx context.Context, tasks Tasks, runner Runner, idle Idle, opts Options, task storage.CollectionTask) error {
	logger := log.With().Int64("task", task.ID).Str("plugin", task.Plugin).Str("person", task.PersonName).
		Str("since", task.Since.Format("2006-01-02")).Str("until", task.Until.Format("2006-01-02")).Int("attempt", task.Attempts).Logger()
	logger.Info().Msg("Worker: task started")

	// The attempt runs on its own context: the heartbeat cancels it when the
	// task is no longer running (cancelled, or claimed by another worker).
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	hbCtx, stopHeartbeat := context.WithCancel(ctx)
	go heartbeat(hbCtx, cancelRun, tasks, task.ID, opts.Lease/3)
	start := time.Now()
	out, err := runner.Run(runCtx, task)
	stopHeartbeat()
	// The bookkeeping outlives a stop of the worker.
	wctx := context.WithoutCancel(ctx)
	elapsed := time.Since(start).Round(time.Second)

	switch {
	case ctx.Err() != nil:
		logger.Warn().Dur("elapsed", elapsed).Msg("Worker: stopped; the task goes back to pending")
		return release(wctx, tasks, task, "worker stopped", time.Now(), out, false)
	case runCtx.Err() != nil:
		// Cancelled, or taken over: the row is not this attempt's any more.
		logger.Warn().Dur("elapsed", elapsed).Msg("Worker: the task is no longer running (cancelled); attempt dropped")
		metrics.CollectionTaskAttemptsTotal.WithLabelValues(task.Plugin, storage.TaskCancelled).Inc()
		return nil
	case errors.Is(err, llm.ErrUnavailable):
		until := time.Now().Add(opts.MaxLLMWait)
		var ue *llm.UnavailableError
		if errors.As(err, &ue) && ue.RetryAt.After(until) {
			// A reset too far away to wait for: the task waits for it instead.
			logger.Warn().Err(err).Time("retry_at", ue.RetryAt).Dur("elapsed", elapsed).
				Msg("Worker: LLM unavailable until its reset; the task waits for it")
			if idle != nil {
				idle.FactsAdded(out.Facts)
			}
			if rErr := release(wctx, tasks, task, err.Error(), ue.RetryAt, out, false); rErr != nil {
				return rErr
			}
			return errWaited
		}
		logger.Warn().Err(err).Dur("elapsed", elapsed).Msg("Worker: LLM unavailable; the task goes back to pending and the worker waits")
		if idle != nil {
			idle.FactsAdded(out.Facts) // the facts stored before the outage
		}
		if rErr := release(wctx, tasks, task, err.Error(), time.Now(), out, false); rErr != nil {
			return rErr
		}
		if back, _ := llm.WaitForEndpoint(ctx, err, until); back {
			return errRecovered
		}
		return errWaited
	case errors.Is(err, search.ErrUnavailable):
		// The search provider is down after the client's retries: the task
		// did not fail, it waits a short time.
		notBefore := time.Now().Add(searchUnavailableWait)
		logger.Warn().Err(err).Time("retry_at", notBefore).Dur("elapsed", elapsed).
			Msg("Worker: search provider unavailable; the task waits for it")
		if idle != nil {
			idle.FactsAdded(out.Facts)
		}
		return release(wctx, tasks, task, err.Error(), notBefore, out, false)
	case errors.Is(err, search.ErrQuota):
		// Every search provider refused for its quota: the task did not
		// fail, it waits, and the worker goes on with the tasks of the other
		// plugins.
		notBefore := time.Now().Add(searchQuotaWait)
		logger.Warn().Err(err).Time("retry_at", notBefore).Dur("elapsed", elapsed).
			Msg("Worker: search quota exhausted; the task waits for it")
		if idle != nil {
			idle.FactsAdded(out.Facts)
		}
		return release(wctx, tasks, task, err.Error(), notBefore, out, false)
	case err == nil && out.Covered:
		logger.Info().Dur("elapsed", elapsed).Int("items", out.Items).Int("facts", out.Facts).Strs("notes", out.Details).Msg("Worker: task done")
		metrics.CollectionTaskAttemptsTotal.WithLabelValues(task.Plugin, storage.TaskDone).Inc()
		if idle != nil {
			idle.FactsAdded(out.Facts)
		}
		// The notes of a done task (a person without a handle) go in its
		// last_error column, so the list says why nothing was fetched.
		return tasks.FinishCollectionTask(wctx, task.ID, storage.TaskDone, strings.Join(out.Details, "; "), out.Items, out.Facts)
	}
	if idle != nil {
		idle.FactsAdded(out.Facts)
	}
	// A failure of the attempt, or a period the fetch log does not cover (a
	// search that failed, a page that would not scrape).
	msg := "period not fully fetched"
	if err != nil {
		msg = err.Error()
	}
	if len(out.Details) > 0 {
		msg += ": " + strings.Join(out.Details, "; ")
	}
	if task.Attempts >= opts.MaxAttempts {
		logger.Error().Str("error", msg).Dur("elapsed", elapsed).Msg("Worker: task failed for good")
		metrics.CollectionTaskAttemptsTotal.WithLabelValues(task.Plugin, storage.TaskFailed).Inc()
		notify(ctx, opts, fmt.Sprintf("❌ <b>Collection task %d failed</b>\n%s · %s · %s to %s\n%s", task.ID,
			html.EscapeString(task.PersonName), task.Plugin, task.Since.Format("2006-01-02"), task.Until.Format("2006-01-02"), html.EscapeString(msg)))
		return tasks.FinishCollectionTask(wctx, task.ID, storage.TaskFailed, msg, out.Items, out.Facts)
	}
	notBefore := time.Now().Add(opts.Backoff * time.Duration(task.Attempts))
	logger.Warn().Str("error", msg).Dur("elapsed", elapsed).Time("retry_at", notBefore).Msg("Worker: attempt failed; the task is retried")
	return release(wctx, tasks, task, msg, notBefore, out, true)
}

// searchQuotaWait is how long a task waits when every search provider refused
// for its quota: the quotas reset by the hour (rate) or the month (credits),
// and a task that tries again costs one search per provider.
const searchQuotaWait = 6 * time.Hour

// searchUnavailableWait is how long a task waits when a search provider
// answered server errors after the client's retries: an outage of minutes.
const searchUnavailableWait = 15 * time.Minute

func release(ctx context.Context, tasks Tasks, task storage.CollectionTask, msg string, notBefore time.Time, out Outcome, countAttempt bool) error {
	metrics.CollectionTaskAttemptsTotal.WithLabelValues(task.Plugin, "released").Inc()
	if err := tasks.ReleaseCollectionTask(ctx, task.ID, msg, notBefore, out.Items, out.Facts, countAttempt); err != nil {
		return fmt.Errorf("task %d: %w", task.ID, err)
	}
	return nil
}

// heartbeat renews the lease of the task every interval until ctx ends, and
// calls cancel when the task is no longer running.
func heartbeat(ctx context.Context, cancel context.CancelFunc, tasks Tasks, id int64, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			running, err := tasks.HeartbeatCollectionTask(ctx, id)
			if err != nil {
				if ctx.Err() == nil {
					log.Warn().Err(err).Int64("task", id).Msg("Worker: heartbeat failed")
				}
				continue
			}
			if !running {
				cancel()
				return
			}
		}
	}
}
