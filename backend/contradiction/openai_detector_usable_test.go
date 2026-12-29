package contradiction

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"digital-mirror/backend/llm"
)

func TestAnswersEveryPair(t *testing.T) {
	const one = "PAIR 1: NO: same position"
	for name, tc := range map[string]struct {
		response string
		n        int
		want     bool
	}{
		"verdict":      {one, 1, true},
		"one of two":   {one, 2, false},
		"both":         {one + "\nPAIR 2: YES: reversal", 2, true},
		"no verdict":   {"I cannot say.", 1, false},
		"other number": {"PAIR 3: NO: x", 1, false},
	} {
		if got := answersEveryPair(tc.response, tc.n); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// TestDetectorAnswerOfTheBox: Claude, absent here, must get a call whose answer
// of the box has no verdict.
func TestDetectorAnswerOfTheBox(t *testing.T) {
	reply := "PAIR 1: NO: same position"
	box := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": reply}, "finish_reason": "stop"}}})
	}))
	defer box.Close()
	r := llm.ClaudeRouting(llm.EndpointClaudeTeam, &llm.ClaudeTeamEndpoint{Binary: "/no/claude", ProcsPerSeat: 1}, "claude-sonnet-5-5")
	r.Tasks[llm.TaskDetect] = llm.Route{Endpoint: llm.EndpointLocal, Model: "claude-sonnet-5-5", Effort: llm.EffortLow, Fallback: llm.EndpointClaudeTeam}
	restore, err := llm.SetRouting(r)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	d := &OpenAIContradictionDetector{client: llm.Config{BaseURL: box.URL, APIKey: "k", ChatModel: "m"}.NewClient("test")}
	pairs := []FactPair{{TextA: "a", TextB: "b"}}
	if got := d.AreContradictoryBatch(context.Background(), pairs); got[0].Error != nil {
		t.Errorf("good answer: %v", got[0].Error)
	}
	reply = "I cannot say."
	if got := d.AreContradictoryBatch(context.Background(), pairs); got[0].Error == nil || !strings.Contains(got[0].Error.Error(), "API call failed") {
		t.Errorf("no verdict: %v, want the error of the call to Claude", got[0].Error)
	}
}
