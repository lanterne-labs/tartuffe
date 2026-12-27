package metrics

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog/log"
)

var (
	// FactsWithoutStance is a backstop for the "every fact has a stance"
	// invariant enforced at insertion time by core.FactInserter. A non-zero
	// value means a fact landed in the database without going through the
	// stance pipeline — investigate, unless the profile is local-extract and
	// Claude was unavailable: the maintenance pass then routes these facts.
	FactsWithoutStance = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Name:      "facts_without_stance_total",
			Help:      "Number of facts of the candidates that are in no stance. Should be 0 once the stance backfill has run.",
		},
	)

	// StanceRoutingsPending is the per-(person, fact) view of the same
	// invariant: mention pairs whose fact is not yet in that person's stances.
	// Non-zero is NORMAL while the nightly stance fan-out drains them; it
	// should trend to ~0 between nights, not stay flat.
	StanceRoutingsPending = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Namespace: Namespace,
			Name:      "stance_routings_pending_total",
			Help:      "Number of (candidate, fact) mention pairs not yet routed into that candidate's stances (the stance fan-out backlog).",
		},
	)
)

// StartStanceInvariantCollector polls the database periodically and updates
// FactsWithoutStance. The query is cheap (NOT EXISTS over an index), so a
// minute-scale interval is fine.
func StartStanceInvariantCollector(ctx context.Context, pool *pgxpool.Pool, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		// Run once immediately so the gauge is populated before the first tick.
		collectStanceInvariant(ctx, pool)

		for {
			select {
			case <-ctx.Done():
				log.Debug().Msg("Stopping stance invariant collector")
				return
			case <-ticker.C:
				collectStanceInvariant(ctx, pool)
			}
		}
	}()
}

// candidateFacts is the FROM clause of the two invariant counts: the facts of
// the candidates, one row per person and fact. Since 2026-11-01 only the
// candidates' facts get a stance (storage.CandidateSQL, repeated here because
// the storage package imports this one): counted over every person, the
// invariants reported the 97 000 facts of the other persons as a violation
// every minute, and the second count, over every mention, asked Postgres for
// more shared memory than the host gives it and failed each time (2026-12-20).
// A duplicate (fact_relations.relation_type = 'duplicate') points to a
// canonical fact and has no stance link of its own by design.
const candidateFacts = `
	FROM fact_mentions fm
	JOIN persons p ON p.id = fm.person_id AND COALESCE(p.attributes->>'candidate', '') = 'true'
	JOIN fact_sources fs ON fm.fact_source_id = fs.id
	JOIN facts f ON f.id = fs.fact_id
	WHERE NOT EXISTS (
		SELECT 1 FROM fact_relations fr
		WHERE fr.specific_fact_id = f.id AND fr.relation_type = 'duplicate'
	)`

// factsWithoutStanceSQL counts the candidates' facts that are in no stance.
const factsWithoutStanceSQL = `SELECT COUNT(DISTINCT f.id)` + candidateFacts + `
	AND NOT EXISTS (SELECT 1 FROM stance_document_facts sdf WHERE sdf.fact_id = f.id)`

// routingsPendingSQL counts the pairs of a candidate and one of their facts
// that is not in a stance of that candidate. A fact without an embedding
// cannot be routed and is counted by the first query only.
const routingsPendingSQL = `SELECT COUNT(*) FROM (
	SELECT DISTINCT fm.person_id, f.id` + candidateFacts + `
	AND f.embedding IS NOT NULL
	AND NOT EXISTS (
		SELECT 1 FROM stance_document_facts sdf
		JOIN stance_documents sd ON sd.id = sdf.stance_document_id
		WHERE sdf.fact_id = f.id AND sd.person_id = fm.person_id
	)) pending`

func collectStanceInvariant(ctx context.Context, pool *pgxpool.Pool) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var count int64
	if err := pool.QueryRow(queryCtx, factsWithoutStanceSQL).Scan(&count); err != nil {
		log.Warn().Err(err).Msg("Failed to compute facts_without_stance gauge")
		return
	}

	FactsWithoutStance.Set(float64(count))
	if count > 0 {
		log.Warn().
			Int64("count", count).
			Msg("Facts of the candidates without a stance; run `dm facts assign-stances` (a fact with a NULL embedding is invisible to it: regenerate its embedding first)")
	}

	var pending int64
	if err := pool.QueryRow(queryCtx, routingsPendingSQL).Scan(&pending); err != nil {
		log.Warn().Err(err).Msg("Failed to compute stance_routings_pending gauge")
		return
	}
	StanceRoutingsPending.Set(float64(pending))
}
