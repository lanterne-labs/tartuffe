package news

import (
	"net/url"
	"strings"

	"digital-mirror/backend/search"
)

// satireSites are the sites that publish invented news as a joke. A search
// by name returns their pages beside the press, and the extraction cannot
// tell: on 2026-12-14 four facts came from two of them (a candidacy, a
// measure for the seniors of Nice, words of the Vatican's spokesman).
var satireSites = []string{
	"legorafi.fr",
	"lamentable.fr",
	"nordpresse.be",
	"scienceinfo.fr",
	"secretnews.fr",
	"actualite.co",
	"lechodelaboucle.fr",
	"franchementpasserieux.fr",
	"theonion.com",
	"babylonbee.com",
}

// isSatire reports whether the page is on a satire site (the host or one of
// its subdomains).
func isSatire(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	for _, site := range satireSites {
		if host == site || strings.HasSuffix(host, "."+site) {
			return true
		}
	}
	return false
}

// withoutSatire drops the search results of the satire sites.
func withoutSatire(results []search.NewsResult) []search.NewsResult {
	kept := results[:0:0]
	for _, r := range results {
		if !isSatire(r.Link) {
			kept = append(kept, r)
		}
	}
	return kept
}
