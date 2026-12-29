package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"digital-mirror/backend/llm"
)

// setExtractionApart routes the extraction to the local endpoint and every
// other task to Claude, as the profile local-extract does.
func setExtractionApart(t *testing.T) {
	t.Helper()
	r := llm.ClaudeRouting(llm.EndpointClaudeTeam, &llm.ClaudeTeamEndpoint{ProcsPerSeat: 2}, "claude-sonnet-5-5")
	r.Tasks[llm.TaskExtract] = llm.Route{Endpoint: llm.EndpointLocal}
	restore, err := llm.SetRouting(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}

// unavailableJudge is a grouping gate at its limit.
type unavailableJudge struct{}

func (unavailableJudge) IsSameOccurrence(context.Context, ClaimEvidence, ClaimEvidence) (OccurrenceVerdict, error) {
	return OccurrenceDifferent, fmt.Errorf("gate: %w", llm.ErrUnavailable)
}

// similarStorer finds one fact similar to every new one.
type similarStorer struct{ fakeInserterStorer }

func (s *similarStorer) FindSimilarActiveFacts(context.Context, SimilarFactQuery) ([]SimilarFact, error) {
	return []SimilarFact{{ID: 99, Text: "veut la retraite à 64 ans"}}, nil
}

// noGroups is a group storer the outage keeps from being asked to group.
type noGroups struct{ GroupStorer }

func (noGroups) LoadClaimSources(context.Context, []int64, []string) (map[int64][]ClaimSource, error) {
	return nil, nil
}

// TestInsertFacts_WaitsForStance: when the extraction has its own endpoint, a
// fact whose stance or grouping meets an unavailable LLM is stored and waits;
// a fact that could not be routed later, another failure, a cancelled run, or
// an extraction on the same endpoint keep the rollback.
func TestInsertFacts_WaitsForStance(t *testing.T) {
	outage := fmt.Errorf("analyze: %w", llm.ErrUnavailable)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx       context.Context
		together  bool // the extraction shares the endpoint
		err       error
		noVector  bool
		ballot    bool
		wantStays bool
	}{
		"outage":                 {err: outage, wantStays: true},
		"refresh pending":        {err: fmt.Errorf("%w: %w", ErrStanceRefreshPending, llm.ErrUnavailable), wantStays: true},
		"extraction not apart":   {err: outage, together: true},
		"another failure":        {err: errors.New("bad answer")},
		"fact without embedding": {err: outage, noVector: true},
		"ballot":                 {err: outage, ballot: true},
		"run cancelled":          {err: outage, ctx: cancelled},
	} {
		t.Run(name, func(t *testing.T) {
			if !tc.together {
				setExtractionApart(t)
			}
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			input := StoreFactInput{SubjectEntity: "p", NormalizedFactText: "veut la retraite à 64 ans", SourceType: "assemblee_debat", OriginalQuote: "la retraite à 64 ans", PublishedAt: &testDate}
			if tc.ballot {
				input.SourceType = BallotSourceType
			}
			if !tc.noVector {
				input.Embedding = []float32{1, 0}
			}
			st := &fakeInserterStorer{}
			_, _, err := NewFactInserter(st, stanceErrProcessor{tc.err}).insertSingleFact(ctx, input)
			if stays := err == nil && st.deleted == 0; stays != tc.wantStays {
				t.Errorf("err = %v, %d deleted; want the fact to stay: %v", err, st.deleted, tc.wantStays)
			}
		})
	}

	t.Run("grouping gate", func(t *testing.T) {
		setExtractionApart(t)
		st := &similarStorer{}
		sp := &countingStanceProcessor{}
		fi := NewFactInserter(st, sp)
		fi.dedupeJudge, fi.groupStorer = unavailableJudge{}, noGroups{}
		input := StoreFactInput{SubjectEntity: "p", NormalizedFactText: "veut la retraite à 64 ans", SourceType: "news", OriginalQuote: "64 ans", PublishedAt: &testDate, Embedding: []float32{1, 0}}
		res, err := fi.InsertFacts(context.Background(), []StoreFactInput{input})
		if err != nil || res.Inserted != 1 || st.deleted != 0 {
			t.Fatalf("err = %v, result %+v, %d deleted; want the fact stored", err, res, st.deleted)
		}
		if sp.calls != 0 {
			t.Errorf("%d stance calls, want none: the fact is ungrouped until the fold", sp.calls)
		}
	})
}
