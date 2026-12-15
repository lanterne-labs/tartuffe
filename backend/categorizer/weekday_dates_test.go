package categorizer

import (
	"testing"
	"time"
)

func TestWeekdayDates(t *testing.T) {
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		name, text, want string
		from, to         time.Time
	}{
		{name: "the article's day given to the day before",
			text: "Marine Le Pen a déclaré maintenir sa confiance à Jordan Bardella le samedi 4 octobre 2026.",
			want: "Marine Le Pen a déclaré maintenir sa confiance à Jordan Bardella le samedi 3 octobre 2026.",
			from: day(2026, 10, 4), to: day(2026, 10, 3)},
		{name: "a day to come",
			text: "La venue de Marine Tondelier, prévue ce jeudi 9 juin 2026, est annulée.",
			want: "La venue de Marine Tondelier, prévue ce jeudi 11 juin 2026, est annulée.",
			from: day(2026, 6, 9), to: day(2026, 6, 11)},
		{name: "the first of the month",
			text: "Il a parlé le dimanche 2 novembre 2026.",
			want: "Il a parlé le dimanche 1er novembre 2026.",
			from: day(2026, 11, 2), to: day(2026, 11, 1)},
		{name: "across a month",
			text: "Elle a voté le Lundi 1er décembre 2026.",
			want: "Elle a voté le Lundi 30 novembre 2026.",
			from: day(2026, 12, 1), to: day(2026, 11, 30)},
		{name: "three days away is kept: last week or next week",
			text: "Elle a été désignée le lundi 25 septembre 2026.",
			want: "Elle a été désignée le lundi 25 septembre 2026."},
		{name: "a right weekday is kept",
			text: "Il a critiqué le Conseil constitutionnel le vendredi 22 mai 2026.",
			want: "Il a critiqué le Conseil constitutionnel le vendredi 22 mai 2026."},
		{name: "no such day is kept",
			text: "Il a parlé le lundi 31 novembre 2026.",
			want: "Il a parlé le lundi 31 novembre 2026."},
		{name: "a date without weekday is kept",
			text: "Il a parlé le 4 octobre 2026.",
			want: "Il a parlé le 4 octobre 2026."},
	} {
		got, shifts := weekdayDates(c.text)
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if c.from.IsZero() != (len(shifts) == 0) {
			t.Errorf("%s: shifts %v", c.name, shifts)
			continue
		}
		if len(shifts) == 1 {
			if !shifts[0].From.Equal(c.from) || !shifts[0].To.Equal(c.to) {
				t.Errorf("%s: shift %v, want %v to %v", c.name, shifts[0], c.from, c.to)
			}
			if to, ok := ShiftedDay(c.from, shifts); !ok || !to.Equal(c.to) {
				t.Errorf("%s: ShiftedDay = %v, %v", c.name, to, ok)
			}
			if _, ok := ShiftedDay(c.to, shifts); ok {
				t.Errorf("%s: a right statement date must not move", c.name)
			}
		}
	}
}
