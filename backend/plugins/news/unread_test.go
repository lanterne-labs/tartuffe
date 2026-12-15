package news

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"digital-mirror/backend/core"
	"digital-mirror/backend/extractor"
	"digital-mirror/backend/plugins"
)

// memUnread is an UnreadStore in memory.
type memUnread struct {
	docs   map[string]*core.SourceDocument
	nextID int64
}

func newMemUnread() *memUnread { return &memUnread{docs: map[string]*core.SourceDocument{}} }

func (m *memUnread) SaveUnreadDocuments(_ context.Context, docs []core.SourceDocument) error {
	for _, d := range docs {
		if _, known := m.docs[d.URL]; known {
			continue
		}
		m.nextID++
		d.ID, d.State = m.nextID, core.DocUnread
		m.docs[d.URL] = &d
	}
	return nil
}

func (m *memUnread) ListUnreadDocuments(_ context.Context, _ string, personID int64, limit int) ([]core.SourceDocument, error) {
	var out []core.SourceDocument
	for id := int64(1); id <= m.nextID && len(out) < limit; id++ {
		for _, d := range m.docs {
			if d.ID == id && d.State == core.DocUnread && d.PersonID == personID {
				out = append(out, *d)
			}
		}
	}
	return out, nil
}

func (m *memUnread) SaveFetchedDocuments(_ context.Context, docs []core.SourceDocument) (map[string]int64, error) {
	ids := map[string]int64{}
	for _, d := range docs {
		old := m.docs[d.URL]
		d.ID, d.State = old.ID, core.DocFetched
		m.docs[d.URL] = &d
		ids[d.URL] = d.ID
	}
	return ids, nil
}

func (m *memUnread) MarkDocumentExtracted(_ context.Context, id int64, _ int) error {
	return m.set(id, core.DocExtracted)
}

func (m *memUnread) MarkDocumentUnreadable(_ context.Context, id int64, _ error) error {
	return m.set(id, core.DocFailed)
}

func (m *memUnread) set(id int64, state string) error {
	for _, d := range m.docs {
		if d.ID == id {
			d.State = state
			return nil
		}
	}
	return fmt.Errorf("no document %d", id)
}

// pageReader answers each URL with what the test set for it.
type pageReader struct {
	pages map[string]string
	errs  map[string]error
	asked []string
}

func (r *pageReader) ExtractContent(url string) (*extractor.ExtractedContent, error) {
	r.asked = append(r.asked, url)
	if err := r.errs[url]; err != nil {
		return nil, err
	}
	return &extractor.ExtractedContent{URL: url, Title: "T", Content: r.pages[url]}, nil
}

func unreadDocs(urls ...string) []core.SourceDocument {
	var out []core.SourceDocument
	for _, u := range urls {
		out = append(out, core.SourceDocument{SourceType: "news", URL: u, PersonID: 7, Title: "from the search"})
	}
	return out
}

func TestReadUnread_APageReadIsFetchedForTheExtraction(t *testing.T) {
	store := newMemUnread()
	p := &Provider{Unread: store}
	target := plugins.Target{Name: "X", PersonID: 7}
	require.NoError(t, p.keepUnread(context.Background(), target, unreadDocs("https://a.example/1", "https://a.example/2")))

	long := strings.Repeat("Un texte d'article assez long. ", 40)
	reader := &pageReader{pages: map[string]string{"https://a.example/1": long, "https://a.example/2": "court"}}
	p.readUnread(context.Background(), target, reader, Options{})

	assert.Equal(t, core.DocFetched, store.docs["https://a.example/1"].State, "a page read waits for the extraction")
	assert.Equal(t, long, store.docs["https://a.example/1"].Content)
	assert.Equal(t, core.DocExtracted, store.docs["https://a.example/2"].State, "a thin page is closed with no facts")
}

func TestReadUnread_AReaderStillOutOfCreditStopsAtTheFirstPage(t *testing.T) {
	store := newMemUnread()
	p := &Provider{Unread: store}
	target := plugins.Target{Name: "X", PersonID: 7}
	require.NoError(t, p.keepUnread(context.Background(), target, unreadDocs("https://a.example/1", "https://a.example/2", "https://a.example/3")))

	out := fmt.Errorf("%w: API returned status 402", extractor.ErrQuota)
	reader := &pageReader{errs: map[string]error{"https://a.example/1": out, "https://a.example/2": out, "https://a.example/3": out}}
	p.readUnread(context.Background(), target, reader, Options{})

	assert.Equal(t, []string{"https://a.example/1"}, reader.asked, "one refused request per run")
	for _, d := range store.docs {
		assert.Equal(t, core.DocUnread, d.State)
	}
}

func TestReadUnread_APageNoReaderCanReadIsEnded(t *testing.T) {
	store := newMemUnread()
	p := &Provider{Unread: store}
	target := plugins.Target{Name: "X", PersonID: 7}
	require.NoError(t, p.keepUnread(context.Background(), target, unreadDocs("https://a.example/gone", "https://a.example/2")))

	long := strings.Repeat("Un texte d'article assez long. ", 40)
	reader := &pageReader{pages: map[string]string{"https://a.example/2": long}, errs: map[string]error{"https://a.example/gone": errors.New("HTTP 404")}}
	p.readUnread(context.Background(), target, reader, Options{})

	assert.Equal(t, core.DocFailed, store.docs["https://a.example/gone"].State)
	assert.Equal(t, core.DocFetched, store.docs["https://a.example/2"].State, "the next page is still read")
}

func TestKeepUnread_AKnownPageKeepsItsDocument(t *testing.T) {
	store := newMemUnread()
	p := &Provider{Unread: store}
	target := plugins.Target{Name: "X", PersonID: 7}
	require.NoError(t, p.keepUnread(context.Background(), target, unreadDocs("https://a.example/1")))
	require.NoError(t, store.set(1, core.DocExtracted))
	require.NoError(t, p.keepUnread(context.Background(), target, unreadDocs("https://a.example/1")))
	assert.Equal(t, core.DocExtracted, store.docs["https://a.example/1"].State)
}

type countUnread int

func (c countUnread) CountUnreadDocuments(context.Context, string) (int, error) { return int(c), nil }

func TestUnreadLine(t *testing.T) {
	line, err := UnreadLine(countUnread(12))(context.Background())
	require.NoError(t, err)
	assert.Empty(t, line, "a few pages are not worth a line")

	line, err = UnreadLine(countUnread(340))(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "340 pages de presse attendent le crédit du lecteur de pages", line)
}
