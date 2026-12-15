package categorizer

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// weekdayDateRe finds a French date written with its weekday in a fact's
// text ("le samedi 4 octobre 2026").
var weekdayDateRe = regexp.MustCompile(`(?i)(lundi|mardi|mercredi|jeudi|vendredi|samedi|dimanche)(\s+)(\d{1,2})(?:er)?(\s+)(janvier|février|mars|avril|mai|juin|juillet|août|septembre|octobre|novembre|décembre)(\s+)(\d{4})`)

var frenchWeekdays = map[string]time.Weekday{
	"dimanche": time.Sunday, "lundi": time.Monday, "mardi": time.Tuesday, "mercredi": time.Wednesday,
	"jeudi": time.Thursday, "vendredi": time.Friday, "samedi": time.Saturday,
}

// DayShift is one date of a fact's text that weekdayDates moved: the day the
// model wrote, and the day that has the weekday of the text.
type DayShift struct {
	From, To time.Time
}

// WeekdayDates is weekdayDates for the repair of stored facts
// (dm facts weekday-dates).
func WeekdayDates(text string) (string, []DayShift) { return weekdayDates(text) }

// weekdayDates corrects the dates of text whose weekday is not the weekday
// of the day written beside it. An article says "samedi" and the model
// computes the day from the article's date: it often gives the article's own
// day ("samedi 4 octobre 2026", a Sunday; audit of 2026-12-15: 67 of the 762
// facts that name a weekday). The weekday is the article's word, so it is
// kept, and the day becomes the nearest day that has it, when that day is 1
// or 2 days away. At 3 days the day before and the day after are as likely
// ("lundi" of last week or of next week), so the text is kept. It returns
// the corrected text and the moved days, so the caller moves a statement
// date that was the wrong day.
func weekdayDates(text string) (string, []DayShift) {
	var shifts []DayShift
	out := weekdayDateRe.ReplaceAllStringFunc(text, func(s string) string {
		m := weekdayDateRe.FindStringSubmatch(s)
		day, _ := strconv.Atoi(m[3])
		year, _ := strconv.Atoi(m[7])
		month := 0
		for i, name := range frenchMonthNames {
			if strings.EqualFold(name, m[5]) {
				month = i + 1
			}
		}
		written := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		if month == 0 || written.Day() != day {
			return s
		}
		want := frenchWeekdays[strings.ToLower(m[1])]
		if written.Weekday() == want {
			return s
		}
		for _, delta := range []int{-1, 1, -2, 2} {
			d := written.AddDate(0, 0, delta)
			if d.Weekday() != want {
				continue
			}
			shifts = append(shifts, DayShift{From: written, To: d})
			dayText := strconv.Itoa(d.Day())
			if d.Day() == 1 {
				dayText = "1er"
			}
			return fmt.Sprintf("%s%s%s%s%s%s%d", m[1], m[2], dayText, m[4], frenchMonthNames[d.Month()-1], m[6], d.Year())
		}
		return s
	})
	return out, shifts
}

// ShiftedDay returns the day a statement date moves to: the To of the shift
// whose From is that day, when there is one.
func ShiftedDay(day time.Time, shifts []DayShift) (time.Time, bool) {
	for _, s := range shifts {
		if s.From.Year() == day.Year() && s.From.YearDay() == day.YearDay() {
			return s.To, true
		}
	}
	return time.Time{}, false
}
