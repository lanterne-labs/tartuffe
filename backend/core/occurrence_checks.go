package core

import (
	"context"
	"crypto/sha256"
	"digital-mirror/backend/llm"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/rs/zerolog/log"
)

// OccurrenceRuleHash identifies the grouping gate's prompt: a verdict stored
// under another hash was given by another rule and is asked again.
func OccurrenceRuleHash() string {
	h := sha256.Sum256([]byte(buildOccurrencePrompt(ClaimEvidence{Text: "\x00"}, ClaimEvidence{Text: "\x00"})))
	return hex.EncodeToString(h[:])[:16]
}

// String is the stored form of a verdict.
func (v OccurrenceVerdict) String() string {
	switch v {
	case OccurrenceSame:
		return "same"
	case OccurrenceContained:
		return "bundle"
	default:
		return "different"
	}
}

// ParseOccurrenceVerdict reads a stored verdict.
func ParseOccurrenceVerdict(s string) (OccurrenceVerdict, error) {
	switch s {
	case "same":
		return OccurrenceSame, nil
	case "bundle":
		return OccurrenceContained, nil
	case "different":
		return OccurrenceDifferent, nil
	}
	return OccurrenceDifferent, fmt.Errorf("unknown occurrence verdict %q", s)
}

// OccurrenceCheckStorer keeps the gate's verdicts on fact pairs. The
// insertion compares a new fact with its 5 nearest groups only; the fold asks
// the pairs no verdict covers and reuses the others.
type OccurrenceCheckStorer interface {
	// LoadOccurrenceChecks returns the verdicts stored under ruleHash for
	// pairs (OrderedPair).
	LoadOccurrenceChecks(ctx context.Context, pairs [][2]int64, ruleHash string) (map[[2]int64]OccurrenceVerdict, error)
	// RecordOccurrenceCheck stores the verdict on the pair a, b under ruleHash.
	RecordOccurrenceCheck(ctx context.Context, a, b int64, ruleHash string, v OccurrenceVerdict) error
}

// FoldSweepStorer is the storage view of the fold sweep of the maintenance.
type FoldSweepStorer interface {
	FactFoldStorer
	// ListPersonsNeedingFold returns the persons with at least two active
	// facts whose active facts changed since their last fold under ruleHash.
	ListPersonsNeedingFold(ctx context.Context, ruleHash string) ([]PersonRecord, error)
	// RecordFold memoizes the fold of the person's current active facts.
	RecordFold(ctx context.Context, personID int64, ruleHash string) error
}

// FoldSweepStats counts what a fold sweep did. Cut is the persons whose fold
// stopped at the budget (FoldCapError): not grouped, not memoized, they stay
// pending with the persons not started.
type FoldSweepStats struct {
	Persons, Clusters, Folded, Cut int
	Asked                          int64
	Pending                        int
}

// RunFoldSweep groups the split occurrences of the persons whose active
// facts changed since their last fold: two groups of one claim that the
// insertion never compared (Glucksmann's primary win stood in 6 groups, and
// each made its own contradiction rows). The persons run as many at once as
// the endpoint serves, under one budget of maxCalls gate calls (0: no cap),
// counted at the call: a person stops before the call the budget has no room
// for. Until 2026-12-08 the budget was read only before a new person, and the
// persons that ran went on without a limit: 7 493 calls for a cap of 2 000,
// every seat at its limit, no detection. A person cut at the budget groups
// nothing and is not memoized; the verdicts it got are stored
// (occurrence_checks), so its next fold asks only the pairs left. A person
// whose fold made no gate error is memoized. An unavailable LLM stops the
// sweep.
func RunFoldSweep(ctx context.Context, storer FoldSweepStorer, judge SameOccurrenceJudge, opts FoldOptions, maxCalls int64) (FoldSweepStats, error) {
	var stats FoldSweepStats
	ruleHash := OccurrenceRuleHash()
	persons, err := storer.ListPersonsNeedingFold(ctx, ruleHash)
	if err != nil {
		return stats, fmt.Errorf("listing the persons to fold: %w", err)
	}
	stats.Pending = len(persons)
	budget := newCallBudget(maxCalls)
	if budget == nil {
		// No cap: the budget still counts the calls.
		budget = &callBudget{max: math.MaxInt64}
	}
	opts.budget = budget
	var mu sync.Mutex
	err = llm.ForEach(ctx, persons, func(ctx context.Context, p PersonRecord) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("fold sweep stopped: %w", err)
		}
		if budget.spent() {
			return nil
		}
		clusters, err := FoldClustersForPerson(ctx, storer, judge, p, opts)
		var capErr *FoldCapError
		if errors.As(err, &capErr) {
			mu.Lock()
			stats.Cut++
			mu.Unlock()
			return nil
		}
		if errors.Is(err, llm.ErrUnavailable) || ctx.Err() != nil {
			return fmt.Errorf("fold sweep stopped at %s: %w", p.Name, errors.Join(err, ctx.Err()))
		}
		if err != nil {
			log.Warn().Err(err).Str("person", p.Name).Msg("Fold sweep: the person failed (continuing)")
			return nil
		}
		folded := 0
		for _, c := range clusters {
			if _, err := ApplyFoldCluster(ctx, storer, p, c); err != nil {
				log.Error().Err(err).Str("person", p.Name).Msg("Fold sweep: grouping a cluster failed")
				continue
			}
			folded++
		}
		if folded == len(clusters) {
			if err := storer.RecordFold(ctx, p.ID, ruleHash); err != nil {
				log.Error().Err(err).Str("person", p.Name).Msg("Fold sweep: recording the fold failed")
			}
		}
		mu.Lock()
		stats.Persons++
		stats.Clusters += len(clusters)
		stats.Folded += folded
		mu.Unlock()
		return nil
	})
	stats.Asked = budget.used.Load()
	log.Info().Int("pending", stats.Pending).Int("persons", stats.Persons).Int("persons_cut", stats.Cut).
		Int("clusters", stats.Clusters).Int("folded", stats.Folded).Int64("gate_calls", stats.Asked).
		Bool("cut_at_cap", maxCalls > 0 && budget.spent()).Msg("Fold sweep finished")
	return stats, err
}
