package categorizer

import (
	"testing"

	"digital-mirror/backend/llm"
)

// The box gets fewer facts per call than Claude: a call must end before
// Cloudflare cuts it.
func TestGroundingBatchSize(t *testing.T) {
	r := llm.ClaudeRouting(llm.EndpointClaudeTeam, &llm.ClaudeTeamEndpoint{ProcsPerSeat: 1}, "claude-sonnet-5-5")
	for name, tc := range map[string]struct {
		route llm.Route
		want  int
	}{
		"claude": {r.Default, groundingBatch},
		"box":    {llm.Route{Endpoint: llm.EndpointLocal}, groundingBatchLocal},
	} {
		r.Tasks[llm.TaskGround] = tc.route
		restore, err := llm.SetRouting(r)
		if err != nil {
			t.Fatal(err)
		}
		if got := groundingBatchSize(); got != tc.want {
			t.Errorf("%s: %d facts per call, want %d", name, got, tc.want)
		}
		restore()
	}
}
