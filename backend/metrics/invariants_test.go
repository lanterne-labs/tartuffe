package metrics

import (
	"strings"
	"testing"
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
