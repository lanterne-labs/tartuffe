package core

import (
	"context"
	"strings"

	"digital-mirror/backend/pairfilter"

	"github.com/rs/zerolog/log"
)

// screenQuoteChars is how much of a source quote the screen reads: the
// length its threshold was measured with.
const screenQuoteChars = 600

// couldBeOneOccurrence asks the screen in front of the grouping judge whether
// x and y could report one occurrence. False means two occurrences, without a
// call to the judge. A screen that cannot answer says true: the judge decides.
func couldBeOneOccurrence(ctx context.Context, screen pairfilter.Filter, x, y ClaimEvidence) bool {
	if screen == nil {
		return true
	}
	if _, off := screen.(pairfilter.All); off {
		return true
	}
	keep, err := screen.Keep(ctx, []pairfilter.Pair{{A: screenEvidence(x), B: screenEvidence(y)}})
	if err != nil || len(keep) != 1 {
		log.Warn().Err(err).Str("filter", screen.Name()).Msg("occurrence screen: no answer, the judge decides")
		return true
	}
	return keep[0]
}

// screenEvidence is a fact with its sources as the screen reads it: the
// layout of writeClaimEvidence without the statement's name, quotes cut at
// screenQuoteChars.
func screenEvidence(e ClaimEvidence) string {
	cut := ClaimEvidence{Text: e.Text, Sources: make([]ClaimSource, len(e.Sources))}
	for i, s := range e.Sources {
		if r := []rune(s.Quote); len(r) > screenQuoteChars {
			s.Quote = string(r[:screenQuoteChars])
		}
		cut.Sources[i] = s
	}
	var b strings.Builder
	writeClaimEvidence(&b, "", cut)
	return strings.TrimPrefix(b.String(), "Statement : ")
}
