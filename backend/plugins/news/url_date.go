package news

import (
	"regexp"
	"strconv"
	"time"
)

// The date many news sites write in the article's URL: /2025/10/15/
// (lemonde, liberation), -29-10-2025- (leparisien), -20251025- (20minutes,
// lefigaro), _AV-202602260332 (bfmtv). It is the last fallback of a page's
// date, after the page's own metadata and the search result's: a page read
// on a retry after a bot check often carries no metadata (lejdd.fr,
// leparisien.fr since 2026-10-28, mirror-rxd).
var (
	urlDateSlashes = regexp.MustCompile(`/((?:19|20)\d{2})/(\d{2})/(\d{2})(?:/|$)`)
	urlDateISO     = regexp.MustCompile(`[/_-]((?:19|20)\d{2})-(\d{2})-(\d{2})(?:[/_.-]|$)`)
	urlDateDMY     = regexp.MustCompile(`[/_-](\d{2})-(\d{2})-((?:19|20)\d{2})(?:[/_.-]|$)`)
	urlDateCompact = regexp.MustCompile(`[/_-]((?:19|20)\d{2})(\d{2})(\d{2})(?:\d{4})?(?:[/_.-]|$)`)
)

// earliestURLYear bounds a date read in a URL: before it, the digits are an
// id, not a date.
const earliestURLYear = 1995

// DateFromURL returns the publication date written in the article's URL, or
// nil when the URL carries none (or a date after now, which is an id).
func DateFromURL(u string, now time.Time) *time.Time {
	type match struct {
		re      *regexp.Regexp
		y, m, d int
	}
	for _, c := range []match{
		{urlDateSlashes, 1, 2, 3},
		{urlDateISO, 1, 2, 3},
		{urlDateDMY, 3, 2, 1},
		{urlDateCompact, 1, 2, 3},
	} {
		for _, sm := range c.re.FindAllStringSubmatch(u, -1) {
			year, _ := strconv.Atoi(sm[c.y])
			month, _ := strconv.Atoi(sm[c.m])
			day, _ := strconv.Atoi(sm[c.d])
			if year < earliestURLYear || month < 1 || month > 12 || day < 1 {
				continue
			}
			t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
			if t.Day() != day || t.After(now) {
				continue
			}
			return &t
		}
	}
	return nil
}

// documentDate is a news page's publication date: the page's own metadata,
// else the date written in its URL, else the search result's. The URL comes
// before the search result: a search engine dates a page by when it indexed
// it again, so an old article without metadata took that day
// (lemonde.fr/en/.../2022/03/14/... stored as 2026-10-25, audit 2026-11-04).
// A page date later than the end of the search window (windowEnd, nil when
// unknown) by more than SearchWindowSlack is not the publication: it is the
// page's update or the day it was served (blast-info.fr 2024 articles dated
// 2026-10-29, pcf.fr's site-wide 2024-11-01 on a 2023 statement; 149 pages,
// audit 2026-11-04c), so the URL or the search date is used instead.
//
// A URL that gives only a year and a month (charliehebdo.fr/2022/09/...)
// bounds the date too: a page date outside that month is a date of another
// part of the page (the sidebar, the latest issues), and the search date is
// used when it falls in that month, else the month's first day. Charlie
// Hebdo's articles of 2021 to 2023 were stored as 2021-07-05 (audit
// 2026-12-02).
func documentDate(page, search *time.Time, url string, windowEnd *time.Time, now time.Time) *time.Time {
	month := MonthFromURL(url, now)
	if page != nil && !LateForWindow(*page, windowEnd) && inMonth(*page, month) {
		return page
	}
	if d := DateFromURL(url, now); d != nil {
		return d
	}
	if month != nil && (search == nil || !inMonth(*search, month)) {
		return month
	}
	return search
}

// urlYearMonth is a /YYYY/MM/ segment of a URL that carries no day.
var urlYearMonth = regexp.MustCompile(`/((?:19|20)\d{2})/(0[1-9]|1[0-2])/`)

// MonthFromURL returns the first day of the year and month written in the
// URL as /YYYY/MM/, or nil when it has none (or one after now).
func MonthFromURL(u string, now time.Time) *time.Time {
	sm := urlYearMonth.FindStringSubmatch(u)
	if sm == nil {
		return nil
	}
	year, _ := strconv.Atoi(sm[1])
	month, _ := strconv.Atoi(sm[2])
	t := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
	if year < earliestURLYear || t.After(now) {
		return nil
	}
	return &t
}

// inMonth reports whether d falls in the month that starts at month (always
// true when month is nil).
func inMonth(d time.Time, month *time.Time) bool {
	if month == nil {
		return true
	}
	return d.Year() == month.Year() && d.Month() == month.Month()
}

// LateForWindow reports whether date falls after the end of the search
// window that found the page, beyond SearchWindowSlack: such a date cannot be
// the page's publication. A nil or zero windowEnd is never late.
func LateForWindow(date time.Time, windowEnd *time.Time) bool {
	return windowEnd != nil && !windowEnd.IsZero() && date.After(windowEnd.Add(SearchWindowSlack))
}

// InURLMonth reports whether d falls in the year and month the URL gives
// (true when the URL gives none).
func InURLMonth(d time.Time, u string, now time.Time) bool {
	return inMonth(d, MonthFromURL(u, now))
}
