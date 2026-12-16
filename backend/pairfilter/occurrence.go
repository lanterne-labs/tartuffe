package pairfilter

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
)

// occurrenceQuestion is the question the threshold was measured with: a
// change of a word moves the probabilities, so measure again before changing
// it.
const occurrenceQuestion = "Do these two statements report one and the same occurrence: the same politician making the same claim, " +
	"or doing the same act, on the same occasion (the same speech, interview, post, vote or event, on the same day " +
	"or within a few days)? True if they are two reports of one occurrence, or if one statement holds the claim of " +
	"the other plus more from the same occasion. False if the claims differ, or if the occasions or the dates differ."

// DefaultOccurrenceThreshold is the probability of "one occurrence" under
// which a pair of facts needs no grouping judge. Measured on 2026-12-16 with
// OpenJev-4B on 2,250 pairs the judge (Opus) read in production: 0.20 clears
// 67.5 % of the 1,500 pairs judged "different" and 5 of the 750 judged "same"
// or "bundle" (0.7 %). 0.10 clears 55.5 % and 5; 0.30 clears 73.1 % and 10;
// 0.50 clears 80.9 % and 20. On the 207 hard pairs a person labelled
// (core/testdata/occurrence_eval_pairs.json), 0.20 clears 18 of the 70
// "different" and 2 of the 137 others.
const DefaultOccurrenceThreshold = 0.20

// NewOccurrenceDecision returns the filter that asks the decision model at
// url whether two facts could report one occurrence. A and B of a pair are
// each a fact with its sources, as the grouping judge reads them; the dates
// are not used. A pair it does not keep is two occurrences.
func NewOccurrenceDecision(url, key string, threshold float64) *Decision {
	return &Decision{url: url, key: key, threshold: threshold, client: &http.Client{Timeout: decisionTimeout},
		name: "occurrence decision model", question: occurrenceQuestion, state: occurrenceState}
}

// occurrenceState lays a pair out for occurrenceQuestion.
func occurrenceState(p Pair) string {
	return fmt.Sprintf("Statement A: %s\n\nStatement B: %s", p.A, p.B)
}

// OccurrenceFromEnv builds the filter in front of the grouping judge:
//
//	PAIR_FILTER_URL              the decision model's /v1/systemone; unset: no filter (All)
//	PAIR_FILTER_KEY              optional bearer token
//	OCCURRENCE_FILTER_THRESHOLD  optional, in (0, 1), or "off": default DefaultOccurrenceThreshold
//
// With a URL, the filter is the decision model with All as its fallback: when
// the model does not answer, every pair goes to the judge.
func OccurrenceFromEnv() (Filter, error) {
	url := os.Getenv("PAIR_FILTER_URL")
	v := os.Getenv("OCCURRENCE_FILTER_THRESHOLD")
	if url == "" || v == "off" {
		return All{}, nil
	}
	threshold := DefaultOccurrenceThreshold
	if v != "" {
		t, err := strconv.ParseFloat(v, 64)
		if err != nil || t <= 0 || t >= 1 {
			return nil, InvalidThresholdError{Name: "OCCURRENCE_FILTER_THRESHOLD", Value: v}
		}
		threshold = t
	}
	return Fallback(NewOccurrenceDecision(url, os.Getenv("PAIR_FILTER_KEY"), threshold), All{}), nil
}

// InvalidThresholdError is a threshold setting that is not a number between
// 0 and 1.
type InvalidThresholdError struct{ Name, Value string }

func (e InvalidThresholdError) Error() string {
	return fmt.Sprintf("%s=%q: want a number between 0 and 1", e.Name, e.Value)
}
