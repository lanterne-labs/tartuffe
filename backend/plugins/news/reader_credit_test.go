package news

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"digital-mirror/backend/digest"
	"digital-mirror/backend/extractor"
	"digital-mirror/backend/plugins"
	"digital-mirror/backend/storage"
)

// fakeStatus is an UnreadStatus: the pages that wait and the last use of the
// reader by metric.
type fakeStatus struct {
	waiting int
	last    map[string]time.Time
	err     error
}

func (f *fakeStatus) CountUnreadDocuments(context.Context, string) (int, error) {
	return f.waiting, nil
}

func (f *fakeStatus) LastJobMetric(_ context.Context, job, metric string) (time.Time, float64, bool, error) {
	at, ok := f.last[metric]
	return at, 1, ok && job == readerJob, f.err
}

func TestUnreadLine(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	for name, c := range map[string]struct {
		waiting int
		last    map[string]time.Time
		want    string
	}{
		"out of credit":                       {2867, map[string]time.Time{readerRefused: ago(1), readerRead: ago(300)}, "lecteur de pages sans crédit : 2867 page(s) de presse attendent"},
		"out of credit, never read":           {2867, map[string]time.Time{readerRefused: ago(1)}, "lecteur de pages sans crédit : 2867 page(s) de presse attendent"},
		"out of credit from the first page":   {1, map[string]time.Time{readerRefused: ago(1)}, "lecteur de pages sans crédit : 1 page(s) de presse attendent"},
		"it reads again, the backlog is high": {2800, map[string]time.Time{readerRefused: ago(3), readerRead: ago(1)}, ""},
		"the backlog stays, no refusal":       {340, map[string]time.Time{readerRefused: ago(90), readerRead: ago(30)}, "340 pages de presse attendent d'être lues"},
		"the backlog stays, nothing recorded": {50, nil, "50 pages de presse attendent d'être lues"},
		"a few pages, no refusal":             {49, nil, ""},
		"nothing waits":                       {0, map[string]time.Time{readerRefused: ago(1)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			line, err := UnreadLine(&fakeStatus{waiting: c.waiting, last: c.last}, func() time.Time { return now })(context.Background())
			require.NoError(t, err)
			assert.Equal(t, c.want, line)
		})
	}

	_, err := UnreadLine(&fakeStatus{waiting: 1, err: errors.New("down")}, time.Now)(context.Background())
	require.Error(t, err)
}

// TestReadUnread_RecordsTheReader: a run records a refusal, or the pages the
// paid reader read; the pages of the local fetch say nothing of the credit.
func TestReadUnread_RecordsTheReader(t *testing.T) {
	long := strings.Repeat("Un texte d'article assez long. ", 40)
	const one, two = "https://a.example/1", "https://a.example/2"
	pages := map[string]string{one: long, two: long}
	quota := map[string]error{two: fmt.Errorf("%w: API returned status 402", extractor.ErrQuota)}
	for name, c := range map[string]struct {
		reader *pageReader
		want   []storage.JobMetric
	}{
		"read":                         {&pageReader{pages: pages}, []storage.JobMetric{{JobType: readerJob, Target: "news", Metric: readerRead, Value: 2}}},
		"read, then refused":           {&pageReader{pages: pages, errs: quota}, []storage.JobMetric{{JobType: readerJob, Target: "news", Metric: readerRefused, Value: 1}}},
		"read by the local fetch only": {&pageReader{pages: pages, local: true}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			store := newMemUnread()
			p := &Provider{Unread: store}
			target := plugins.Target{Name: "X", PersonID: 7}
			require.NoError(t, p.keepUnread(context.Background(), target, unreadDocs(one, two)))
			p.readUnread(context.Background(), target, c.reader, Options{})
			assert.Equal(t, c.want, store.uses)
		})
	}
}

// digestStore is a digest.Store in memory.
type digestStore struct {
	last time.Time
	now  func() time.Time
}

func (s *digestStore) DigestCounts(context.Context, time.Time) (digest.Counts, error) {
	return digest.Counts{Facts: 88}, nil
}
func (s *digestStore) LastJobAt(context.Context, string) (time.Time, bool, error) {
	return time.Time{}, false, nil
}
func (s *digestStore) LastDigest(context.Context) (time.Time, int, bool, error) {
	return s.last, 0, !s.last.IsZero(), nil
}
func (s *digestStore) RecordDigest(context.Context, digest.Counts, int) error {
	s.last = s.now()
	return nil
}

// TestUnreadLineInTheDigest: the message goes out once a day while the reader
// is out of credit, a send that fails is tried again, and the line is gone
// from the next digest once the reader reads.
func TestUnreadLineInTheDigest(t *testing.T) {
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	status := &fakeStatus{waiting: 2867, last: map[string]time.Time{readerRefused: now.Add(-time.Hour)}}
	var sent []string
	sendErr := errors.New("telegram API returned status 502")
	d := &digest.Digest{Store: &digestStore{now: clock}, Hour: 8, Zone: time.UTC, Now: clock,
		Send: func(_ context.Context, m string) error {
			if sendErr == nil {
				sent = append(sent, m)
			}
			return sendErr
		},
		More: []func(context.Context) (string, error){UnreadLine(status, clock)}}
	ctx := context.Background()

	require.Error(t, d.Tick(ctx))
	sendErr = nil
	for range 3 {
		now = now.Add(time.Minute)
		status.last[readerRefused] = now // each run is refused again
		require.NoError(t, d.Tick(ctx))
	}
	require.Len(t, sent, 1, "sent after the failure, and once a day")
	assert.Contains(t, sent[0], "⚠️ À regarder : lecteur de pages sans crédit : 2867 page(s) de presse attendent")

	now = now.Add(24 * time.Hour)
	status.waiting = 2800
	status.last[readerRead] = now.Add(-time.Hour)
	require.NoError(t, d.Tick(ctx))
	require.Len(t, sent, 2)
	assert.Contains(t, sent[1], "✅ Rien d'urgent", "the reader reads: nothing to do while the backlog goes down")
}
