package storage

import (
	"context"
	"fmt"
)

// DocumentText is the stored text of a page.
type DocumentText struct {
	ID      int64
	URL     string
	Content string
}

// ListDocumentTextsOfHost returns the documents of the source type on the
// host (as in the URL, "www.publicsenat.fr") that have a text, by id, up to
// limit (0: all).
func (s *PostgresStorer) ListDocumentTextsOfHost(ctx context.Context, sourceType, host string, limit int) ([]DocumentText, error) {
	if limit <= 0 {
		limit = 1 << 30
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, url, content
		FROM source_documents
		WHERE source_type = $1 AND content IS NOT NULL AND content <> ''
		  AND (url LIKE 'https://' || $2 || '/%' OR url LIKE 'http://' || $2 || '/%')
		ORDER BY id
		LIMIT $3`, sourceType, host, limit)
	if err != nil {
		return nil, fmt.Errorf("listing the documents of %s: %w", host, err)
	}
	defer rows.Close()
	var out []DocumentText
	for rows.Next() {
		var d DocumentText
		if err := rows.Scan(&d.ID, &d.URL, &d.Content); err != nil {
			return nil, fmt.Errorf("scanning a document of %s: %w", host, err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// FactQuote is the quote a fact was taken from on one page.
type FactQuote struct {
	FactID int64
	Quote  string
}

// ListFactQuotesOfURL returns the quotes of the facts whose source is the URL.
func (s *PostgresStorer) ListFactQuotesOfURL(ctx context.Context, url string) ([]FactQuote, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT fact_id, COALESCE(original_quote, '')
		FROM fact_sources
		WHERE source_url = $1
		ORDER BY fact_id`, url)
	if err != nil {
		return nil, fmt.Errorf("listing the fact quotes of %s: %w", url, err)
	}
	defer rows.Close()
	var out []FactQuote
	for rows.Next() {
		var q FactQuote
		if err := rows.Scan(&q.FactID, &q.Quote); err != nil {
			return nil, fmt.Errorf("scanning a fact quote of %s: %w", url, err)
		}
		out = append(out, q)
	}
	return out, rows.Err()
}
