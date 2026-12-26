package extractor

import "time"

// ExtractedContent holds the structured data retrieved from a web page.
type ExtractedContent struct {
	// URL is the URL the page was read at, after the redirects the fetch
	// followed: the source of the facts, which may differ from the URL asked.
	URL string `json:"url"`
	// Title is the title of the web page.
	Title string `json:"title"`
	// DatePublished is the publication date found on the page, if available.
	DatePublished *time.Time `json:"date_published,omitempty"` // Use pointer for optional field
	// Content is the main textual content extracted from the page.
	Content string `json:"content"`
	// RawHTML is the raw HTML source, optional, might be useful for debugging.
	RawHTML string `json:"raw_html,omitempty"` // Optional raw HTML
	// Paid says that the paid reader (WebcrawlerAPI) read the page: its
	// account has credit.
	Paid bool `json:"-"`
	// Add other metadata fields as needed from the scraper (e.g., Author)
}

// ContentExtractor defines the interface for extracting structured content from a given URL.
// Implementations might use scraping APIs (like Apify) or local scraping libraries.
type ContentExtractor interface {
	// ExtractContent fetches the content from the given URL and returns it in a structured format.
	// It returns an ExtractedContent struct or an error if extraction fails.
	ExtractContent(url string) (*ExtractedContent, error)
}

// RedirectedError is a failed extraction of a page that redirected: URL is
// where the redirects led. A fallback extractor reads that URL instead of
// the one asked, so the page is stored under its own URL and not under a
// redirect link (a Google result link) the fallback cannot see through.
type RedirectedError struct {
	URL string
	Err error
}

func (e *RedirectedError) Error() string { return e.Err.Error() + " (redirected to " + e.URL + ")" }

func (e *RedirectedError) Unwrap() error { return e.Err }
