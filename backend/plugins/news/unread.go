package news

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"digital-mirror/backend/core"
	"digital-mirror/backend/extractor"
	"digital-mirror/backend/plugins"
	"digital-mirror/backend/webfetch"
)

// The unread pages: a page the local fetch cannot read (a 403, a thin text)
// goes to a paid reader. When that reader is out of credit the page is not
// lost and does not hold its search window open: it is stored without content
// (core.DocUnread), and each later run of the person tries the oldest ones
// again. The first page the reader still refuses ends the try of the run, so a
// reader without credit costs one refused request per run.

// unreadPerRun is how many unread pages one run of a person reads.
const unreadPerRun = 20

// UnreadStore is the storage of the unread pages.
// *storage.PostgresStorer implements it.
type UnreadStore interface {
	SaveUnreadDocuments(ctx context.Context, docs []core.SourceDocument) error
	ListUnreadDocuments(ctx context.Context, sourceType string, personID int64, limit int) ([]core.SourceDocument, error)
	SaveFetchedDocuments(ctx context.Context, docs []core.SourceDocument) (map[string]int64, error)
	MarkDocumentExtracted(ctx context.Context, id int64, factsCount int) error
	MarkDocumentUnreadable(ctx context.Context, id int64, readErr error) error
}

// keepUnread stores the pages the reader refused for its credit.
func (p *Provider) keepUnread(ctx context.Context, target plugins.Target, docs []core.SourceDocument) error {
	if len(docs) == 0 {
		return nil
	}
	if err := p.unreadStore().SaveUnreadDocuments(ctx, docs); err != nil {
		return fmt.Errorf("news: keeping the unread pages: %w", err)
	}
	log.Warn().Str("target", target.Name).Int("pages", len(docs)).
		Msg("news: the page reader is out of credit; the pages wait as unread")
	return nil
}

// readUnread tries again the oldest unread pages of the target. A page read is
// saved as fetched, and the extraction of the run takes it. A page no reader
// can read is ended. The first page the reader refuses for its credit stops
// the try. A failure here never fails the run: the pages stay unread.
func (p *Provider) readUnread(ctx context.Context, target plugins.Target, reader extractor.ContentExtractor, opts Options) {
	if target.PersonID == 0 || reader == nil {
		return
	}
	store := p.unreadStore()
	docs, err := store.ListUnreadDocuments(ctx, "news", target.PersonID, unreadPerRun)
	if err != nil {
		log.Error().Err(err).Str("target", target.Name).Msg("news: the unread pages were not listed")
		return
	}
	read := 0
	for _, doc := range docs {
		if ctx.Err() != nil {
			return
		}
		content, err := reader.ExtractContent(doc.URL)
		if errors.Is(err, extractor.ErrQuota) {
			log.Warn().Str("target", target.Name).Int("unread", len(docs)).Int("read", read).
				Msg("news: the page reader is still out of credit; the unread pages wait")
			return
		}
		if err != nil {
			log.Warn().Err(err).Str("url", doc.URL).Msg("news: no reader can read the page; it is ended")
			webfetch.Note(ctx, "news", doc.URL, "article_failed")
			if mErr := store.MarkDocumentUnreadable(ctx, doc.ID, err); mErr != nil {
				log.Error().Err(mErr).Str("url", doc.URL).Msg("news: the unreadable page was not ended")
				return
			}
			continue
		}
		if content == nil {
			content = &extractor.ExtractedContent{}
		}
		title := content.Title
		if title == "" {
			title = doc.Title
		}
		ids, err := store.SaveFetchedDocuments(ctx, []core.SourceDocument{{
			SourceType:  "news",
			URL:         doc.URL,
			PersonID:    doc.PersonID,
			Title:       title,
			Content:     content.Content,
			PublishedAt: documentDate(content.DatePublished, doc.PublishedAt, doc.URL, opts.DateTo, time.Now()),
			Metadata:    doc.Metadata,
		}})
		if err != nil {
			log.Error().Err(err).Str("url", doc.URL).Msg("news: the page read was not saved")
			return
		}
		read++
		if len(strings.TrimSpace(content.Content)) < minArticleContentLen {
			webfetch.Note(ctx, "news", doc.URL, "article_thin")
			if err := store.MarkDocumentExtracted(ctx, ids[doc.URL], 0); err != nil {
				log.Error().Err(err).Str("url", doc.URL).Msg("news: the thin page was not closed")
				return
			}
			continue
		}
		webfetch.Note(ctx, "news", doc.URL, "article_ok")
	}
	if read > 0 {
		log.Info().Str("target", target.Name).Int("read", read).Msg("news: unread pages read")
	}
}

// unreadStore is the store of the unread pages: the test's, else the database.
func (p *Provider) unreadStore() UnreadStore {
	if p.Unread != nil {
		return p.Unread
	}
	return p.Storer
}

// UnreadCounter counts the unread pages. *storage.PostgresStorer implements it.
type UnreadCounter interface {
	CountUnreadDocuments(ctx context.Context, sourceType string) (int, error)
}

// unreadWorthALine is how many unread pages the daily digest reports from.
const unreadWorthALine = 50

// UnreadLine gives the daily digest its line on the unread pages: empty under
// unreadWorthALine pages.
func UnreadLine(store UnreadCounter) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		n, err := store.CountUnreadDocuments(ctx, "news")
		if err != nil {
			return "", err
		}
		if n < unreadWorthALine {
			return "", nil
		}
		return fmt.Sprintf("%d pages de presse attendent le crédit du lecteur de pages", n), nil
	}
}
