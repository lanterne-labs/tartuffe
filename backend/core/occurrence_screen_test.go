package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"digital-mirror/backend/pairfilter"
)

type fixedScreen struct {
	keep bool
	err  error
	got  []pairfilter.Pair
}

func (f *fixedScreen) Name() string { return "fixed" }
func (f *fixedScreen) Keep(_ context.Context, pairs []pairfilter.Pair) ([]bool, error) {
	f.got = pairs
	if f.err != nil {
		return nil, f.err
	}
	return []bool{f.keep}, nil
}

func TestCouldBeOneOccurrence(t *testing.T) {
	day := time.Date(2026, 5, 21, 0, 0, 0, 0, time.UTC)
	x := ClaimEvidence{Text: "fact a", Sources: []ClaimSource{{Outlet: "x.com", PublishedAt: &day, Quote: strings.Repeat("é", 700)}}}
	y := ClaimEvidence{Text: "fact b"}
	ctx := context.Background()

	if !couldBeOneOccurrence(ctx, nil, x, y) || !couldBeOneOccurrence(ctx, pairfilter.All{}, x, y) {
		t.Fatal("without a screen every pair goes to the judge")
	}
	s := &fixedScreen{keep: false}
	if couldBeOneOccurrence(ctx, s, x, y) {
		t.Fatal("a pair the screen clears needs no judge")
	}
	wantA := "fact a\n  source: x.com, published 2026-05-21, quote: \"" + strings.Repeat("é", 600) + "\""
	if s.got[0].A != wantA || s.got[0].B != "fact b" {
		t.Errorf("the screen read:\n%q\n%q", s.got[0].A, s.got[0].B)
	}
	if !couldBeOneOccurrence(ctx, &fixedScreen{keep: true}, x, y) {
		t.Fatal("a pair the screen keeps goes to the judge")
	}
	if !couldBeOneOccurrence(ctx, &fixedScreen{err: errors.New("down")}, x, y) {
		t.Fatal("a screen that cannot answer leaves the pair to the judge")
	}
}
