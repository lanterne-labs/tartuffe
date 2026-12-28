package contradiction

import "testing"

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
