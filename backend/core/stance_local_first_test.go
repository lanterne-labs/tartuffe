package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"digital-mirror/backend/llm"
)

// TestTopicAnswerOfTheBox: Claude, absent here, must get the topic calls whose
// answer of the box is JSON of the wrong shape; the good ones stay on the box.
func TestTopicAnswerOfTheBox(t *testing.T) {
	var reply string
	box := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": reply}, "finish_reason": "stop"}}})
	}))
	defer box.Close()
	r := llm.ClaudeRouting(llm.EndpointClaudeTeam, &llm.ClaudeTeamEndpoint{Binary: "/no/claude", ProcsPerSeat: 1}, "claude-sonnet-5-5")
	r.Tasks[llm.TaskStanceAssign] = llm.Route{Endpoint: llm.EndpointLocal, Model: "claude-sonnet-5-5", Effort: llm.EffortLow, Fallback: llm.EndpointClaudeTeam}
	restore, err := llm.SetRouting(r)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	sm := &StanceManager{client: llm.Config{BaseURL: box.URL, APIKey: "k", ChatModel: "m"}.NewClient("test")}
	pick := func() error {
		_, err := sm.pickTopicsByLabel(context.Background(), "x", []StanceDocument{{ID: 7, ClusterLabel: "retraites"}})
		return err
	}
	assign := func() error {
		_, err := sm.assignTopicFromCandidates(context.Background(), "x", []StanceCandidate{{ID: 7, Label: "retraites"}})
		return err
	}
	for _, tc := range []struct {
		name  string
		call  func() error
		reply string
		box   bool
	}{
		{"pick one", pick, `{"topic_indexes":[1]}`, true},
		{"pick none", pick, `{"topic_indexes":[]}`, true},
		{"pick without a list", pick, `{"reasoning":"x"}`, false},
		{"assign", assign, `{"assigned_topic_index":1}`, true},
		{"assign new", assign, `{"assigned_topic_index":0,"new_topic_label":"santé"}`, true},
		{"assign new without a label", assign, `{"assigned_topic_index":0}`, false},
		{"assign outside the list", assign, `{"assigned_topic_index":2}`, false},
		{"assign with a list", assign, `[1]`, false},
	} {
		reply = tc.reply
		if err := tc.call(); (err == nil) != tc.box {
			t.Errorf("%s: %v, want the answer of the box: %v", tc.name, err, tc.box)
		}
	}
}
