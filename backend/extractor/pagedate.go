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
	if yearGuess(d) && !markupGives(doc, d) {
		return nil
	}
	return &d
}

// yearGuess reports whether d is the first of January at midnight: the date
// the finder returns when all it found is a year (a copyright line, or a year
// in the text).
func yearGuess(d time.Time) bool {
	return d.Month() == time.January && d.Day() == 1 && d.Hour() == 0 && d.Minute() == 0 && d.Second() == 0
}

// markupGives reports whether the page's own markup (metadata, <time>, the
// date elements) gives the day d, without the finder's search of the text.
// The text search takes the oldest year the article mentions for the page's
// date: an interview of December 2026 that recalls « a dirigé le gouvernement
// de mai 2005 à mai 2007 » was stored as published on 2005-01-01, and its
// five facts were dated to 2005 (audit of 2026-12-10). A page really published
// on a first of January says so in its markup.
func markupGives(doc *html.Node, d time.Time) bool {
	r, err := htmldate.FromDocument(doc, htmldate.Options{UseOriginalDate: true, SkipExtensiveSearch: true})
	if err != nil || r.DateTime.IsZero() {
		return false
	}
	return r.DateTime.Year() == d.Year() && r.DateTime.YearDay() == d.YearDay()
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
