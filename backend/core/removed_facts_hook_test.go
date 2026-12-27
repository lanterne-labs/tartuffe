package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// A fact a person removed from a source is not stored again when the source
// is extracted again (prod 2479); another fact of the same source is.
func TestRemovedFactIsNotStoredAgain(t *testing.T) {
	var asked []string
	UseRemovedFacts(func(_ context.Context, url, text, _ string) (bool, error) {
		asked = append(asked, url)
		return text == "Test Person est favorable à la retraite à 60 ans.", nil
	})
	defer UseRemovedFacts(nil)

	st := &furnitureStorer{}
	fi := NewFactInserter(st, fakeStanceProcessor{})
	fact := func(text string) StoreFactInput {
		return StoreFactInput{SubjectEntity: "Test Person", NormalizedFactText: text, OriginalQuote: "une citation assez longue",
			SourceType: "news", SourceURL: "https://example.test/programme", PublishedAt: &testDate}
	}
	res, err := fi.InsertFacts(context.Background(), []StoreFactInput{
		fact("Test Person est favorable à la retraite à 60 ans."),
		fact("Test Person veut rétablir l'impôt sur la fortune."),
	})
	if err != nil {
		t.Fatalf("InsertFacts: %v", err)
	}
	if st.inserted != 1 || res.Skipped != 1 || len(asked) != 2 {
		t.Fatalf("inserted=%d skipped=%d asked=%d, want 1, 1, 2", st.inserted, res.Skipped, len(asked))
	}
}

// A lookup that fails lets the fact in, except when the run was stopped: a
// deploy cancels the lookup, and a fact a person removed must not come back
// for it (2026-12-26).
func TestRemovedFactLookupFails(t *testing.T) {
	defer UseRemovedFacts(nil)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		lookup   error
		inserted int
		stops    bool
	}{
		{"the run was stopped", canceled, context.Canceled, 0, true},
		{"the database failed", context.Background(), errors.New("connection refused"), 2, false},
		{"the lookup alone timed out", context.Background(), context.DeadlineExceeded, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			UseRemovedFacts(func(context.Context, string, string, string) (bool, error) {
				return false, fmt.Errorf("looking up the removed facts: %w", tc.lookup)
			})
			st := &furnitureStorer{}
			fact := StoreFactInput{SubjectEntity: "Test Person", NormalizedFactText: "Test Person a déclaré X.",
				OriginalQuote: "une citation assez longue", SourceType: "news",
				SourceURL: "https://example.test/programme", PublishedAt: &testDate}
			res, err := NewFactInserter(st, fakeStanceProcessor{}).InsertFacts(tc.ctx, []StoreFactInput{fact, fact})
			if tc.stops && (!errors.Is(err, tc.lookup) || !FailsDocument(tc.ctx, err)) {
				t.Errorf("err = %v, want the cancellation, which leaves the document unfinished", err)
			}
			if !tc.stops && err != nil {
				t.Errorf("err = %v, want none", err)
			}
			if st.inserted != tc.inserted || res.Skipped != 0 {
				t.Errorf("inserted=%d skipped=%d, want %d, 0", st.inserted, res.Skipped, tc.inserted)
			}
		})
	}
}
