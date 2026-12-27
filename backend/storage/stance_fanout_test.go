package storage

import (
	"context"
	"digital-mirror/backend/core"
	"digital-mirror/backend/llm"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pgvector "github.com/pgvector/pgvector-go"
	"github.com/stretchr/testify/require"
)

// truncateFanoutTables clears the fixture tables, retrying on deadlock: the
// background stance-invariant collector polls these tables, and a multi-table
// TRUNCATE racing its SELECT can hit 40P01 under `go test -p 1` suite runs.
func truncateFanoutTables(t *testing.T, storer *PostgresStorer) {
	t.Helper()
	ctx := context.Background()
	const stmt = "TRUNCATE TABLE stance_document_facts, stance_documents, fact_mentions, fact_sources, fact_relations, facts RESTART IDENTITY CASCADE"
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if _, err = storer.pool.Exec(ctx, stmt); err == nil {
			return
		}
		if !strings.Contains(err.Error(), "40P01") && !strings.Contains(err.Error(), "deadlock") {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	require.NoError(t, err)
}

// TestStanceFanoutPendingSet covers the person-scoped orphan derivation that
// drives the stance fan-out (mirror-py3): a fact mentioned by three persons
// but stance-routed only for its subject must surface as an orphan for BOTH
// other persons (the old unscoped queries considered it globally stanced),
// duplicates and embedding-less facts must be excluded, and routing a pair
// must remove it (idempotent, self-terminating). Also pins
// the orphan listing the manual `dm facts assign-stances` uses.
func TestStanceFanoutPendingSet(t *testing.T) {
	storer, teardown := setupTestDB(t)
	defer teardown()
	ctx := context.Background()

	truncateFanoutTables(t, storer)

	subjectID, _, err := storer.AddPerson(ctx, "Fanout Subject")
	require.NoError(t, err)
	otherA, _, err := storer.AddPerson(ctx, "Fanout Other A")
	require.NoError(t, err)
	otherB, _, err := storer.AddPerson(ctx, "Fanout Other B")
	require.NoError(t, err)

	emb := pgvector.NewHalfVector(makeUnitEmbedding(0))
	insertFact := func(text string, withEmbedding bool) int64 {
		var id int64
		if withEmbedding {
			require.NoError(t, storer.pool.QueryRow(ctx,
				"INSERT INTO facts (fact_text, canonical_verb, embedding) VALUES ($1, 'voted', $2) RETURNING id",
				text, emb).Scan(&id))
		} else {
			require.NoError(t, storer.pool.QueryRow(ctx,
				"INSERT INTO facts (fact_text) VALUES ($1) RETURNING id", text).Scan(&id))
		}
		return id
	}
	mention := func(factID int64, personIDs ...int64) {
		var sourceID int64
		require.NoError(t, storer.pool.QueryRow(ctx,
			"INSERT INTO fact_sources (fact_id, source_url, source_type) VALUES ($1, 'https://example.test', 'assemblee_law_page') RETURNING id",
			factID).Scan(&sourceID))
		for _, pid := range personIDs {
			_, err := storer.pool.Exec(ctx,
				"INSERT INTO fact_mentions (fact_source_id, person_id) VALUES ($1, $2)", sourceID, pid)
			require.NoError(t, err)
		}
	}
	addStanceWithFact := func(personID, factID int64, label string) int64 {
		stanceID, err := storer.InsertStanceDocument(ctx, core.StanceDocument{
			PersonID:         personID,
			ClusterLabel:     label,
			ClusterEmbedding: makeUnitEmbedding(0),
			Summary:          "s",
			KeyFactIDs:       []int64{factID},
			FactCount:        1,
		})
		require.NoError(t, err)
		require.NoError(t, storer.AddFactToStance(ctx, stanceID, factID))
		return stanceID
	}

	// A fact mentioned by three persons, in the subject's stance only.
	voteFact := insertFact("a voté POUR le texte de loi : « Loi A »", true)
	mention(voteFact, subjectID, otherA, otherB)
	addStanceWithFact(subjectID, voteFact, "loi A")

	// Duplicate-marked fact: mentioned by another person but must never be pending.
	dupFact := insertFact("duplicate member", true)
	mention(dupFact, otherA)
	_, err = storer.pool.Exec(ctx,
		"INSERT INTO fact_relations (general_fact_id, specific_fact_id, relation_type) VALUES ($1, $2, 'duplicate')",
		voteFact, dupFact)
	require.NoError(t, err)

	// Embedding-less fact: cannot be routed, must not surface.
	noEmbFact := insertFact("no embedding yet", false)
	mention(noEmbFact, otherB)

	// Both other persons carry an orphan; the subject is fully routed.
	persons, err := storer.ListPersonsWithOrphanFacts(ctx)
	require.NoError(t, err)
	personIDs := make(map[int64]bool)
	for _, p := range persons {
		personIDs[p.ID] = true
	}
	require.True(t, personIDs[otherA], "person A must be listed (the fact is not in any of their stances)")
	require.True(t, personIDs[otherB], "person B must be listed")
	require.False(t, personIDs[subjectID], "subject already routed, not listed")

	// The fact is an orphan for each other person despite the subject's stance.
	orphansA, err := storer.ListOrphanFactsForPerson(ctx, otherA)
	require.NoError(t, err)
	require.Len(t, orphansA, 1)
	require.Equal(t, voteFact, orphansA[0].ID)
	require.NotEmpty(t, orphansA[0].FactText)
	require.NotEmpty(t, orphansA[0].Embedding)

	orphansB, err := storer.ListOrphanFactsForPerson(ctx, otherB)
	require.NoError(t, err)
	require.Len(t, orphansB, 1)
	require.Equal(t, voteFact, orphansB[0].ID)

	// Routing the fact for person B removes exactly B's pending pair.
	addStanceWithFact(otherB, voteFact, "loi A")
	orphansB, err = storer.ListOrphanFactsForPerson(ctx, otherB)
	require.NoError(t, err)
	require.Empty(t, orphansB, "routed pair leaves the pending set")

	persons, err = storer.ListPersonsWithOrphanFacts(ctx)
	require.NoError(t, err)
	personIDs = map[int64]bool{}
	for _, p := range persons {
		personIDs[p.ID] = true
	}
	require.True(t, personIDs[otherA])
	require.False(t, personIDs[otherB])
}

// TestGetFactStanceMapPersonScoped pins the person-scoped fact→stance lookup:
// with one fact in two persons' stances, each person resolves to their OWN
// stance, never an arbitrary one.
func TestGetFactStanceMapPersonScoped(t *testing.T) {
	storer, teardown := setupTestDB(t)
	defer teardown()
	ctx := context.Background()

	truncateFanoutTables(t, storer)

	personP, _, err := storer.AddPerson(ctx, "Scoped P")
	require.NoError(t, err)
	personQ, _, err := storer.AddPerson(ctx, "Scoped Q")
	require.NoError(t, err)

	var factID int64
	require.NoError(t, storer.pool.QueryRow(ctx,
		"INSERT INTO facts (fact_text) VALUES ('fact in two stances') RETURNING id").Scan(&factID))

	mkStance := func(personID int64, label string) int64 {
		id, err := storer.InsertStanceDocument(ctx, core.StanceDocument{
			PersonID: personID, ClusterLabel: label,
			ClusterEmbedding: makeUnitEmbedding(0), Summary: "s",
			KeyFactIDs: []int64{factID}, FactCount: 1,
		})
		require.NoError(t, err)
		require.NoError(t, storer.AddFactToStance(ctx, id, factID))
		return id
	}
	stanceP := mkStance(personP, "p-topic")
	stanceQ := mkStance(personQ, "q-topic")

	// A third person carrying no membership resolves to none.
	personR, _, err := storer.AddPerson(ctx, "Scoped R")
	require.NoError(t, err)

	m, err := storer.GetFactStanceMap(ctx, personP, []int64{factID})
	require.NoError(t, err)
	require.Equal(t, map[int64]int64{factID: stanceP}, m)
	m, err = storer.GetFactStanceMap(ctx, personQ, []int64{factID})
	require.NoError(t, err)
	require.Equal(t, map[int64]int64{factID: stanceQ}, m)
	m, err = storer.GetFactStanceMap(ctx, personR, []int64{factID})
	require.NoError(t, err)
	require.Empty(t, m)
}

// TestStanceAssignSweep: the maintenance pass gives a stance to a candidate's
// fact stored without one, leaves the ballots and the facts of the other
// persons alone, and keeps the fact waiting while the LLM is unavailable.
func TestStanceAssignSweep(t *testing.T) {
	storer, teardown := setupTestDB(t)
	defer teardown()
	ctx := context.Background()
	truncateFanoutTables(t, storer)

	emb := pgvector.NewHalfVector(makeUnitEmbedding(0))
	add := func(name, attributes, sourceType string) (personID int64) {
		require.NoError(t, storer.pool.QueryRow(ctx,
			"INSERT INTO persons (name, attributes) VALUES ($1, $2::jsonb) ON CONFLICT (name) DO UPDATE SET attributes = EXCLUDED.attributes RETURNING id", name, attributes).Scan(&personID))
		var factID, sourceID int64
		require.NoError(t, storer.pool.QueryRow(ctx,
			"INSERT INTO facts (fact_text, canonical_verb, embedding) VALUES ('veut la retraite à 64 ans', 'declared', $1) RETURNING id", emb).Scan(&factID))
		require.NoError(t, storer.pool.QueryRow(ctx,
			"INSERT INTO fact_sources (fact_id, source_url, source_type, published_at) VALUES ($1, 'https://example.test', $2, NOW()) RETURNING id", factID, sourceType).Scan(&sourceID))
		_, err := storer.pool.Exec(ctx, "INSERT INTO fact_mentions (fact_source_id, person_id) VALUES ($1, $2)", sourceID, personID)
		require.NoError(t, err)
		return personID
	}
	candidate := add("sweep candidate", `{"candidate": true}`, "news")
	add("sweep candidate", `{"candidate": true}`, core.BallotSourceType)
	add("sweep voter", `{"candidate": true}`, core.BallotSourceType)
	add("sweep other", `{}`, "news")

	var up atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"Insufficient credits"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"reasoning\":\"r\",\"assigned_topic_index\":0,\"new_topic_label\":\"âge de la retraite\",\"new_topic_label_en\":\"retirement age\"}"}}]}`))
	}))
	defer srv.Close()
	t.Setenv("FALLBACK_URL", srv.URL+"/v1")
	t.Setenv("FALLBACK_CHAT_MODEL", "stub")
	t.Setenv("FALLBACK_KEY", "k")
	t.Setenv("OPEN_AI_API", "http://127.0.0.1:1/v1")
	t.Setenv("OPEN_AI_KEY", "k")
	t.Setenv("OPEN_AI_CHAT_MODEL", "primary")
	llm.MarkPrimaryDown("sweep test")
	defer llm.MarkPrimaryUp()
	sm, err := core.NewStanceManagerFromEnv(storer)
	require.NoError(t, err)

	persons, err := storer.ListCandidatesWithOrphanStatements(ctx)
	require.NoError(t, err)
	require.Len(t, persons, 1)
	require.Equal(t, candidate, persons[0].ID)

	_, err = core.RunStanceAssignSweep(ctx, storer, sm, 10)
	require.ErrorIs(t, err, llm.ErrUnavailable)
	left, err := storer.ListOrphanStatementsForPerson(ctx, candidate)
	require.NoError(t, err)
	require.Len(t, left, 1, "the fact keeps waiting")

	up.Store(true)
	stats, err := core.RunStanceAssignSweep(ctx, storer, sm, 10)
	require.NoError(t, err)
	require.Equal(t, int64(1), stats.Assigned)
	persons, err = storer.ListCandidatesWithOrphanStatements(ctx)
	require.NoError(t, err)
	require.Empty(t, persons)
}
