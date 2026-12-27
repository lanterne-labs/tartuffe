package metrics

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The two invariant counts are over the candidates' facts: the facts of the
// other persons get no stance by design, and counting them reported a
// violation every minute (2026-12-20).
func TestInvariantCountsAreOverTheCandidates(t *testing.T) {
	for name, q := range map[string]string{"facts without a stance": factsWithoutStanceSQL, "routings pending": routingsPendingSQL} {
		if !strings.Contains(q, "p.attributes->>'candidate'") {
			t.Errorf("%s: the count is not limited to the candidates", name)
		}
		if !strings.Contains(q, "relation_type = 'duplicate'") {
			t.Errorf("%s: the count includes the grouped duplicates", name)
		}
	}
}

// What each count holds, on the database: a candidate's fact in no stance is
// in both; in another person's stance, or without an embedding, in one; a fact
// of a person who is not a candidate, a duplicate and a routed fact in none;
// a fact with two sources counts once.
func TestInvariantCountsOnTheDatabase(t *testing.T) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // the fixtures are never committed

	id := func(sql string, args ...any) int64 {
		t.Helper()
		var v int64
		if err := tx.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const vector = `array_fill(0.1::real, ARRAY[4096])::halfvec(4096)`
	person := func(name, attributes string) int64 {
		return id(`INSERT INTO persons (name, attributes) VALUES ($1, $2::jsonb) RETURNING id`, name, attributes)
	}
	stance := func(personID int64) int64 {
		return id(`INSERT INTO stance_documents (person_id, cluster_label, cluster_embedding, summary)
			VALUES ($1, 'invariant test', `+vector+`, 's') RETURNING id`, personID)
	}
	fact := func(personID int64, embedded bool, urls ...string) int64 {
		f := id(`INSERT INTO facts (fact_text, embedding) VALUES ('invariant test', CASE WHEN $1 THEN `+vector+` END) RETURNING id`, embedded)
		for _, u := range urls {
			src := id(`INSERT INTO fact_sources (fact_id, source_url) VALUES ($1, $2) RETURNING id`, f, u)
			exec(`INSERT INTO fact_mentions (fact_source_id, person_id) VALUES ($1, $2)`, src, personID)
		}
		return f
	}
	route := func(stanceID, factID int64) {
		exec(`INSERT INTO stance_document_facts (stance_document_id, fact_id) VALUES ($1, $2)`, stanceID, factID)
	}
	withoutBefore, pendingBefore := id(factsWithoutStanceSQL), id(routingsPendingSQL)

	candidate := person("Invariant Candidate", `{"candidate": true}`)
	other := person("Invariant Other", `{}`)
	own, others := stance(candidate), stance(other)
	const a, b = "https://example.test/a", "https://example.test/b"

	unrouted := fact(candidate, true, a, b)
	route(others, fact(candidate, true, a))
	fact(candidate, false, a)
	fact(other, true, a)
	route(own, fact(candidate, true, a))
	exec(`INSERT INTO fact_relations (general_fact_id, specific_fact_id, relation_type) VALUES ($1, $2, 'duplicate')`,
		unrouted, fact(candidate, true, a))

	if got := id(factsWithoutStanceSQL) - withoutBefore; got != 2 {
		t.Errorf("facts without a stance: %d, want 2 (the unrouted one and the one without an embedding)", got)
	}
	if got := id(routingsPendingSQL) - pendingBefore; got != 2 {
		t.Errorf("routings pending: %d, want 2 (the unrouted one and the one in another person's stance only)", got)
	}
}
