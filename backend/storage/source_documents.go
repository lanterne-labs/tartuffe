package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"time"

	"digital-mirror/backend/core"
)

// The shared document table references persons.id like a plugin table:
// documents follow a merged person, and deleting a person's facts forgets
// the person's documents so its sources are fetched and extracted again.
func init() {
	RegisterPersonTable(PersonTable{
		Name:       "source_documents",
		RepointSQL: `UPDATE source_documents SET person_id = $2 WHERE person_id = $1`,
		ResetSQL:   `DELETE FROM source_documents WHERE person_id = $1`,
	})
}

// saveBatch is how many documents one SaveFetchedDocuments round trip
// carries. A débats run saves its whole backlog at once (~9k documents on
// the first run), which is minutes of latency one INSERT at a time.
const saveBatch = 500

// SaveFetchedDocuments upserts documents by (source_type, url) into the
// fetched state and returns their ids keyed by url. A refetch of a known URL
// replaces the content, stamps fetched_at and restarts the attempts: the
// previous extraction was of other content.
func (s *PostgresStorer) SaveFetchedDocuments(ctx context.Context, docs []core.SourceDocument) (map[string]int64, error) {
	ids := make(map[string]int64, len(docs))
	for start := 0; start < len(docs); start += saveBatch {
		end := start + saveBatch
		if end > len(docs) {
			end = len(docs)
		}
		if err := s.saveFetchedChunk(ctx, docs[start:end], ids); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func (s *PostgresStorer) saveFetchedChunk(ctx context.Context, docs []core.SourceDocument, into map[string]int64) error {
	n := len(docs)
	sourceTypes := make([]string, n)
	urls := make([]string, n)
	personIDs := make([]*int64, n)
	titles := make([]string, n)
	contents := make([]string, n)
	published := make([]*time.Time, n)
	metas := make([][]byte, n)
	for i, doc := range docs {
		meta := []byte("{}")
		if doc.Metadata != nil {
			var err error
			if meta, err = json.Marshal(doc.Metadata); err != nil {
				return fmt.Errorf("encoding metadata of %s: %w", doc.URL, err)
			}
		}
		sourceTypes[i], urls[i], titles[i], contents[i], published[i], metas[i] =
			doc.SourceType, doc.URL, doc.Title, doc.Content, doc.PublishedAt, meta
		if doc.PersonID != 0 {
			id := doc.PersonID
			personIDs[i] = &id
		}
	}

	rows, err := s.pool.Query(ctx, `
		INSERT INTO source_documents (source_type, url, person_id, title, content, published_at, metadata, state)
		SELECT d.source_type, d.url, d.person_id, d.title, d.content, d.published_at, d.metadata, $8
		FROM unnest($1::text[], $2::text[], $3::bigint[], $4::text[], $5::text[], $6::timestamptz[], $7::jsonb[])
		     AS d(source_type, url, person_id, title, content, published_at, metadata)
		ON CONFLICT (source_type, url) DO UPDATE SET
		    person_id = COALESCE(EXCLUDED.person_id, source_documents.person_id),
		    title = EXCLUDED.title,
		    content = EXCLUDED.content,
		    published_at = COALESCE(EXCLUDED.published_at, source_documents.published_at),
		    metadata = EXCLUDED.metadata,
		    fetched_at = NOW(),
		    state = EXCLUDED.state,
		    attempts = 0,
		    extracted_at = NULL,
		    facts_count = 0,
		    last_error = NULL
		RETURNING id, url`,
		sourceTypes, urls, personIDs, titles, contents, published, metas, core.DocFetched)
	if err != nil {
		return fmt.Errorf("saving %d documents: %w", n, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var url string
		if err := rows.Scan(&id, &url); err != nil {
			return fmt.Errorf("scanning saved document: %w", err)
		}
		into[url] = id
	}
	return rows.Err()
}

// KnownDocumentURLs returns which of urls already have a document of the
// source type, in any state.
func (s *PostgresStorer) KnownDocumentURLs(ctx context.Context, sourceType string, urls []string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT url FROM source_documents WHERE source_type = $1 AND url = ANY($2)`, sourceType, urls)
	if err != nil {
		return nil, fmt.Errorf("listing known %s documents: %w", sourceType, err)
	}
	defer rows.Close()
	known := map[string]bool{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, fmt.Errorf("scanning known document: %w", err)
		}
		known[u] = true
	}
	return known, rows.Err()
}

// DocumentURL names a document by its id and URL.
type DocumentURL struct {
	ID  int64
	URL string
}

// ListDocumentsUnderGoogleRedirect returns the documents of the source type
// stored under a Google redirect link (google.com/goto, google.com/url)
// instead of the page's own URL, by id.
func (s *PostgresStorer) ListDocumentsUnderGoogleRedirect(ctx context.Context, sourceType string) ([]DocumentURL, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, url FROM source_documents
		WHERE source_type = $1 AND url ~ '^https?://(www\.)?google\.[a-z.]+/(goto|url)'
		ORDER BY id`, sourceType)
	if err != nil {
		return nil, fmt.Errorf("listing %s documents under a google redirect: %w", sourceType, err)
	}
	defer rows.Close()
	var out []DocumentURL
	for rows.Next() {
		var d DocumentURL
		if err := rows.Scan(&d.ID, &d.URL); err != nil {
			return nil, fmt.Errorf("scanning document: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// MoveDocumentURL stores the document under url, the page's own URL, and
// reports whether it did: a page already known under that URL keeps its own
// document, and the redirect's copy stays as it is.
func (s *PostgresStorer) MoveDocumentURL(ctx context.Context, id int64, url string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE source_documents d SET url = $2
		WHERE d.id = $1
		  AND NOT EXISTS (SELECT 1 FROM source_documents o WHERE o.source_type = d.source_type AND o.url = $2)`, id, url)
	if err != nil {
		return false, fmt.Errorf("moving document %d to %s: %w", id, url, err)
	}
	return tag.RowsAffected() > 0, nil
}

// ListUnfinishedDocuments returns the documents still to extract: fetched
// ones, and failed ones with attempts left, oldest fetch first. personID 0
// means every person; a zero publishedSince any publication date.
func (s *PostgresStorer) ListUnfinishedDocuments(ctx context.Context, sourceType string, personID int64, publishedSince time.Time, limit int) ([]core.SourceDocument, error) {
	var since *time.Time
	if !publishedSince.IsZero() {
		since = &publishedSince
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, source_type, url, COALESCE(person_id, 0), title, content, published_at, metadata,
		       fetched_at, state, attempts, facts_count
		FROM source_documents
		WHERE source_type = $1 AND ($2 = 0 OR person_id = $2)
		  AND (state = $3 OR (state = $4 AND attempts < $5))
		  AND ($7::timestamptz IS NULL OR published_at >= $7)
		ORDER BY fetched_at, id
		LIMIT $6`,
		sourceType, personID, core.DocFetched, core.DocFailed, core.MaxExtractionAttempts, limit, since)
	if err != nil {
		return nil, fmt.Errorf("listing unfinished %s documents: %w", sourceType, err)
	}
	defer rows.Close()
	return scanDocuments(rows)
}

// scanDocuments reads documents from a query selecting the full row.
func scanDocuments(rows pgx.Rows) ([]core.SourceDocument, error) {
	var out []core.SourceDocument
	for rows.Next() {
		var d core.SourceDocument
		var meta []byte
		var published *time.Time
		if err := rows.Scan(&d.ID, &d.SourceType, &d.URL, &d.PersonID, &d.Title, &d.Content, &published, &meta,
			&d.FetchedAt, &d.State, &d.Attempts, &d.FactsCount); err != nil {
			return nil, fmt.Errorf("scanning document: %w", err)
		}
		d.PublishedAt = published
		if len(meta) > 0 {
			if err := json.Unmarshal(meta, &d.Metadata); err != nil {
				return nil, fmt.Errorf("decoding metadata of document %d: %w", d.ID, err)
			}
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// MarkDocumentExtracted moves the document to extracted with its facts count.
// The content stays: a review checks a fact against its page, and a new
// extraction rule can be tried on the stored pages (review of 2026-10-30,
// mirror-9hr; the text of a news page is about 24 KB).
func (s *PostgresStorer) MarkDocumentExtracted(ctx context.Context, id int64, factsCount int) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE source_documents
		SET state = $2, facts_count = $3, last_error = NULL,
		    attempts = attempts + 1, extracted_at = NOW()
		WHERE id = $1`, id, core.DocExtracted, factsCount)
	if err != nil {
		return fmt.Errorf("marking document %d extracted: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("marking document %d extracted: no such document", id)
	}
	return nil
}

// MarkDocumentFailed records a failed extraction attempt; the content stays
// for the retry.
func (s *PostgresStorer) MarkDocumentFailed(ctx context.Context, id int64, extractErr error) error {
	msg := ""
	if extractErr != nil {
		msg = extractErr.Error()
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE source_documents
		SET state = $2, last_error = $3, attempts = attempts + 1, extracted_at = NOW()
		WHERE id = $1`, id, core.DocFailed, msg)
	if err != nil {
		return fmt.Errorf("marking document %d failed: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("marking document %d failed: no such document", id)
	}
	return nil
}

// ListDocuments returns up to limit documents of the source type with an id
// above afterID, by id: keyset pagination over the whole table.
func (s *PostgresStorer) ListDocuments(ctx context.Context, sourceType string, afterID int64, limit int) ([]core.SourceDocument, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, source_type, url, COALESCE(person_id, 0), title, content, published_at, metadata,
		       fetched_at, state, attempts, facts_count
		FROM source_documents
		WHERE source_type = $1 AND id > $2
		ORDER BY id
		LIMIT $3`, sourceType, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing %s documents: %w", sourceType, err)
	}
	defer rows.Close()
	return scanDocuments(rows)
}

// SetDocumentContent restores the content and the publication date of a
// document whose text was deleted at extraction (before 2026-10-30).
func (s *PostgresStorer) SetDocumentContent(ctx context.Context, id int64, content string, publishedAt *time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE source_documents SET content = $2, published_at = COALESCE($3, published_at) WHERE id = $1`,
		id, content, publishedAt)
	if err != nil {
		return fmt.Errorf("setting the content of document %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("setting the content of document %d: no such document", id)
	}
	return nil
}

// ListNewsURLsWithoutText returns up to limit URLs of the news sources of the
// candidates' facts (of everyone's when candidatesOnly is false) whose page
// text is not stored: the documents extracted before 2026-10-30 lost it, and
// the pages read before the documents table have no row. The pages of the
// facts of a contradiction come first. A URL whose refetch failed is not
// given again.
func (s *PostgresStorer) ListNewsURLsWithoutText(ctx context.Context, candidatesOnly bool, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT fs.source_url
		FROM fact_sources fs
		JOIN fact_mentions fm ON fm.fact_source_id = fs.id
		JOIN persons p ON p.id = fm.person_id
		WHERE fs.source_type = 'news'
		  AND ($1 = false OR `+CandidateSQL+`)
		  AND NOT EXISTS (SELECT 1 FROM fact_relations r WHERE r.relation_type = 'duplicate' AND r.specific_fact_id = fs.fact_id)
		  AND NOT EXISTS (SELECT 1 FROM source_documents d WHERE d.url = fs.source_url
		                  AND (d.content <> '' OR d.metadata ? 'refetch_failed'))
		GROUP BY fs.source_url
		ORDER BY bool_or(EXISTS (SELECT 1 FROM contradictions c WHERE fs.fact_id IN (c.fact_a_id, c.fact_b_id))) DESC,
		         COUNT(DISTINCT fs.fact_id) DESC, fs.source_url
		LIMIT $2`, candidatesOnly, limit)
	if err != nil {
		return nil, fmt.Errorf("listing the news pages without text: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, fmt.Errorf("listing the news pages without text: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// StoreRefetchedArticle keeps the text of a news page read again, under url
// (the URL its facts cite). The document stays or is created in the
// extracted state: its facts exist, and the worker must not extract it
// again. Its stored date and title stand when it has them.
func (s *PostgresStorer) StoreRefetchedArticle(ctx context.Context, url, title, content string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO source_documents (source_type, url, title, content, state, extracted_at, metadata)
		VALUES ('news', $1, $2, $3, 'extracted', now(), jsonb_build_object('refetched_at', now()))
		ON CONFLICT (source_type, url) DO UPDATE
		SET content = EXCLUDED.content,
		    title = CASE WHEN source_documents.title = '' THEN EXCLUDED.title ELSE source_documents.title END,
		    metadata = source_documents.metadata || jsonb_build_object('refetched_at', now())`,
		url, title, content)
	if err != nil {
		return fmt.Errorf("storing the refetched page %s: %w", url, err)
	}
	return nil
}

// MarkRefetchFailed records that the page of url could not be read again
// (gone, behind a paywall, refused), so the refetch does not ask for it at
// every run. The document keeps its state.
func (s *PostgresStorer) MarkRefetchFailed(ctx context.Context, url, reason string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO source_documents (source_type, url, content, state, extracted_at, metadata)
		VALUES ('news', $1, '', 'extracted', now(), jsonb_build_object('refetch_failed', $2::text))
		ON CONFLICT (source_type, url) DO UPDATE
		SET metadata = source_documents.metadata || jsonb_build_object('refetch_failed', $2::text)`,
		url, reason)
	if err != nil {
		return fmt.Errorf("marking the refetch of %s failed: %w", url, err)
	}
	return nil
}

// SaveUnreadDocuments stores pages a search found and no reader could read
// yet (core.DocUnread), without content. A URL that already has a document,
// in any state, keeps it.
func (s *PostgresStorer) SaveUnreadDocuments(ctx context.Context, docs []core.SourceDocument) error {
	for _, doc := range docs {
		meta := []byte("{}")
		if doc.Metadata != nil {
			var err error
			if meta, err = json.Marshal(doc.Metadata); err != nil {
				return fmt.Errorf("encoding metadata of %s: %w", doc.URL, err)
			}
		}
		var personID *int64
		if doc.PersonID != 0 {
			id := doc.PersonID
			personID = &id
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO source_documents (source_type, url, person_id, title, content, published_at, metadata, state)
			VALUES ($1, $2, $3, $4, '', $5, $6, $7)
			ON CONFLICT (source_type, url) DO NOTHING`,
			doc.SourceType, doc.URL, personID, doc.Title, doc.PublishedAt, meta, core.DocUnread); err != nil {
			return fmt.Errorf("saving the unread document %s: %w", doc.URL, err)
		}
	}
	return nil
}

// ListUnreadDocuments returns the pages of the person still to read
// (core.DocUnread), the oldest first.
func (s *PostgresStorer) ListUnreadDocuments(ctx context.Context, sourceType string, personID int64, limit int) ([]core.SourceDocument, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, source_type, url, COALESCE(person_id, 0), title, content, published_at, metadata,
		       fetched_at, state, attempts, facts_count
		FROM source_documents
		WHERE source_type = $1 AND person_id = $2 AND state = $3
		ORDER BY fetched_at, id
		LIMIT $4`, sourceType, personID, core.DocUnread, limit)
	if err != nil {
		return nil, fmt.Errorf("listing unread %s documents: %w", sourceType, err)
	}
	defer rows.Close()
	return scanDocuments(rows)
}

// CountUnreadDocuments counts the pages of the source type still to read.
func (s *PostgresStorer) CountUnreadDocuments(ctx context.Context, sourceType string) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM source_documents WHERE source_type = $1 AND state = $2`,
		sourceType, core.DocUnread).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting unread %s documents: %w", sourceType, err)
	}
	return n, nil
}

// MarkDocumentUnreadable ends an unread document no reader can read: it is
// failed with no attempt left, so its URL is not fetched again.
func (s *PostgresStorer) MarkDocumentUnreadable(ctx context.Context, id int64, readErr error) error {
	msg := ""
	if readErr != nil {
		msg = readErr.Error()
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE source_documents SET state = $2, last_error = $3, attempts = $4, extracted_at = NOW()
		WHERE id = $1 AND state = $5`, id, core.DocFailed, msg, core.MaxExtractionAttempts, core.DocUnread); err != nil {
		return fmt.Errorf("marking document %d unreadable: %w", id, err)
	}
	return nil
}
