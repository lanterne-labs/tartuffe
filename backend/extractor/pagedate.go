package extractor

import (
	"bytes"
	"strings"
	"time"

	htmldate "github.com/markusmobius/go-htmldate"
	"golang.org/x/net/html"
)

// pageDate is the publication date of a news page, as the date finder of
// trafilatura reads it (the page's metadata, else its text), with one change:
// the links are not read, neither their <time> elements nor their addresses.
// Such a date belongs to the page the link points to: an archive link in a
// sidebar, a "related article". A
// page with no date of its own then took the sidebar's: three recent articles
// of revolutionpermanente.fr were stored as published on 2018-11-11, the date
// of an "RP dimanche" issue linked in the sidebar (audit of 2026-12-02).
// It returns nil when the page gives no date, or a date before the web.
func pageDate(body []byte) *time.Time {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	dropLinks(doc)
	r, err := htmldate.FromDocument(doc, htmldate.Options{UseOriginalDate: true})
	if err != nil || r.DateTime.IsZero() || r.DateTime.Year() < earliestPageYear {
		return nil
	}
	d := r.DateTime
	return &d
}

// dropLinks removes every <a> element and what it holds.
func dropLinks(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "a") {
			n.RemoveChild(c)
		} else {
			dropLinks(c)
		}
		c = next
	}
}
