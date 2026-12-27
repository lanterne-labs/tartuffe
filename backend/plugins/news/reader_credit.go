package news

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"digital-mirror/backend/storage"
)

// The credit of the paid page reader: each run that used the reader records
// how it ended, and the daily digest says when the reader is out of credit or
// the unread pages (unread.go) stay unread.

const (
	// readerJob is the job_metrics job of the paid page reader.
	readerJob = "page_reader"
	// readerRefused counts the pages of a run the reader refused for its
	// credit; readerRead the pages it read in a run without a refusal.
	readerRefused = "refused"
	readerRead    = "read"
)

// readerUse counts what the paid reader did in a step of a run.
type readerUse struct{ refused, read int }

// recordReader records the use of the paid reader. A refusal wins over the
// pages read before it: the credit ended during the step. A page the local
// fetch read says nothing of the credit and is not counted.
func (p *Provider) recordReader(ctx context.Context, use readerUse) {
	m := storage.JobMetric{JobType: readerJob, Target: "news"}
	switch {
	case use.refused > 0:
		m.Metric, m.Value = readerRefused, float64(use.refused)
	case use.read > 0:
		m.Metric, m.Value = readerRead, float64(use.read)
	default:
		return
	}
	if err := p.unreadStore().RecordJobMetrics(ctx, []storage.JobMetric{m}); err != nil {
		log.Error().Err(err).Msg("news: the use of the page reader was not recorded")
	}
}

// UnreadStatus is what the digest's line reads.
// *storage.PostgresStorer implements it.
type UnreadStatus interface {
	CountUnreadDocuments(ctx context.Context, sourceType string) (int, error)
	LastJobMetric(ctx context.Context, jobType, metric string) (at time.Time, value float64, ok bool, err error)
}

const (
	// unreadWorthALine is how many unread pages the digest reports from while
	// the reader did not refuse any for its credit.
	unreadWorthALine = 50
	// readerIdle is how long without a page read makes a backlog one that
	// stays: a reader that works reads some every day (the watch list).
	readerIdle = 24 * time.Hour
)

// UnreadLine gives the daily digest its line on the unread pages:
//   - the reader's last answer is a refusal for its credit: the line says so,
//     whatever the number of pages that wait;
//   - it read no page for readerIdle and unreadWorthALine pages or more wait;
//   - else none: the reader reads, and the backlog goes down by itself.
func UnreadLine(store UnreadStatus, now func() time.Time) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		n, err := store.CountUnreadDocuments(ctx, "news")
		if err != nil || n == 0 {
			return "", err
		}
		refusedAt, _, refused, err := store.LastJobMetric(ctx, readerJob, readerRefused)
		if err != nil {
			return "", err
		}
		readAt, _, read, err := store.LastJobMetric(ctx, readerJob, readerRead)
		if err != nil {
			return "", err
		}
		switch {
		case refused && (!read || refusedAt.After(readAt)):
			return fmt.Sprintf("lecteur de pages sans crédit : %d page(s) de presse attendent", n), nil
		case n >= unreadWorthALine && (!read || now().Sub(readAt) > readerIdle):
			return fmt.Sprintf("%d pages de presse attendent d'être lues", n), nil
		}
		return "", nil
	}
}
