package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const boxReply = `{"choices":[{"message":{"content":"box"},"finish_reason":"stop"}]}`

// localFirstClient routes TaskStanceAssign and TaskDetect to box first, with a
// fake Claude seat behind it.
func localFirstClient(t *testing.T, box http.HandlerFunc) (*Client, *Routing) {
	t.Helper()
	prev := localFirstRetryDelay
	localFirstRetryDelay = time.Millisecond
	t.Cleanup(func() { localFirstRetryDelay = prev })
	srv := httptest.NewServer(box)
	t.Cleanup(srv.Close)
	bin, _ := fakeClaude(t, teamSuccess, "", 0)
	r := ClaudeRouting(EndpointClaudeTeam, teamEndpoint(bin), "claude-sonnet-5-5")
	if err := r.applyLocalFirst("stance-assign, detect"); err != nil {
		t.Fatal(err)
	}
	setRouting(t, r) // validates it
	return &Client{BaseLLMClient: NewBaseLLMClient("test"), URL: srv.URL, Model: "m"}, r
}

func assignReq() ChatRequest {
	return ChatRequest{Messages: []ChatMessage{{Role: "user", Content: "x"}}, MaxTokens: 10, Task: TaskStanceAssign}
}

// The box answers a local-first task, with the thinking of the task; the other
// tasks do not reach it.
func TestLocalFirstUsesTheBox(t *testing.T) {
	var last atomic.Value
	var calls atomic.Int32
	c, _ := localFirstClient(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(req.Body)
		last.Store(string(b))
		fmt.Fprint(w, boxReply)
	})
	req := assignReq()
	if got, _, err := c.Chat(context.Background(), req); err != nil || got != "box" {
		t.Fatalf("stance-assign: %q %v, want the box", got, err)
	}
	req.Task = TaskDetect
	if got, _, err := c.Chat(context.Background(), req); err != nil || got != "box" {
		t.Fatalf("detect: %q %v, want the box", got, err)
	}
	var sent struct {
		MaxTokens int `json:"max_tokens"`
	}
	if err := json.Unmarshal([]byte(last.Load().(string)), &sent); err != nil || sent.MaxTokens != 10+ThinkingBudgetTokens {
		t.Errorf("detect must think on the box: max_tokens %d %v", sent.MaxTokens, err)
	}
	req.Task = TaskVerify
	if got, _, err := c.Chat(context.Background(), req); err != nil || got == "box" {
		t.Fatalf("verify: %q %v, want Claude", got, err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("%d calls reached the box, want 2", n)
	}
}

// Claude takes a call the box cannot answer. Only an outage makes the next
// calls skip the box; a refused request or a bad reply says nothing of it.
func TestLocalFirstFallsBackToClaude(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		body    string
		perCall int32 // tries of one call
		skips   bool
	}{
		"box away":        {502, "bad gateway", 2, true},
		"request refused": {400, "context too long", 1, false},
		"empty reply":     {200, `{"choices":[]}`, 1, false},
		"not JSON":        {200, `oops`, 1, false},
		"key unknown":     {401, "unauthorized", 1, true},
		"text refused":    {403, "forbidden", 1, false},
		"error in a 200":  {200, `{"error":{"message":"` + strings.Repeat("oops", 5000) + `"}}`, 1, false},
		"cut reply":       {200, `{"choices":[{"message":{"content":"{\"a"},"finish_reason":"length"}]}`, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			// OpenRouter must never answer: its model was not measured.
			router := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("the call went to OpenRouter")
			}))
			defer router.Close()
			t.Setenv("FALLBACK_URL", router.URL)
			t.Setenv("FALLBACK_CHAT_MODEL", "other")
			var calls atomic.Int32
			c, r := localFirstClient(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			for range 2 {
				if got, _, err := c.Chat(context.Background(), assignReq()); err != nil || got == "" || strings.Contains(got, "oops") {
					t.Fatalf("got %q %v, want Claude's answer", got, err)
				}
			}
			want := 2 * tc.perCall
			if tc.skips {
				want = tc.perCall
			}
			if n := calls.Load(); n != want {
				t.Errorf("%d tries on the box for two calls, want %d", n, want)
			}
			if got := r.skips.skipped(EndpointLocal); got != tc.skips {
				t.Errorf("box skipped = %v, want %v", got, tc.skips)
			}
		})
	}
}

// Five calls in a row without a usable answer are an outage, whatever the kind:
// a login page answers 200, an expired key 403.
func TestLocalFirstSkipsAUselessBox(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"login page": {200, "<html>Sign in</html>"},
		"cut":        {200, `{"choices":[{"message":{"content":"{"},"finish_reason":"length"}]}`},
		"unreadable": {200, `{"choices":[{"message":{"content":"no"},"finish_reason":"stop"}]}`},
		"refused":    {403, "forbidden"},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			c, r := localFirstClient(t, func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 3 { // a good reply in between starts the count again
					fmt.Fprint(w, boxReply)
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			req := assignReq()
			req.Usable = func(s string) bool { return s != "no" }
			for range 10 {
				if got, _, err := c.Chat(context.Background(), req); err != nil || got == "" {
					t.Fatalf("got %q %v", got, err)
				}
			}
			if n := calls.Load(); n != 3+localUselessMax {
				t.Errorf("%d calls reached the box, want %d: two bad, one good, five bad, then none", n, 3+localUselessMax)
			}
			// A probe without a usable answer renews the skip at once.
			r.skips.mu.Lock()
			r.skips.m[EndpointLocal].until = time.Now().Add(-time.Second)
			r.skips.mu.Unlock()
			if _, _, err := c.Chat(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if n := calls.Load(); n != 4+localUselessMax || !r.skips.skipped(EndpointLocal) {
				t.Errorf("%d calls, skipped %v: the probe must reach the box and renew the skip", n, r.skips.skipped(EndpointLocal))
			}
		})
	}
}

// The error text of the box goes to the log cut, not whole.
func TestLocalReplyErrorIsCut(t *testing.T) {
	long := strings.Repeat("x", 100000)
	for _, body := range []string{long, `{"choices":[],"id":"` + long + `"}`, `{"error":{"message":"` + long + `"}}`} {
		if _, _, err := decodeLocalReply(assignReq(), []byte(body)); err == nil || len(err.Error()) > 2*maxOutputSnippet {
			t.Errorf("%.20s: want a short error", body)
		}
	}
}

// A call that waits too long for its turn goes to Claude; a busy box is not away.
func TestLocalFirstWaitsNotForLong(t *testing.T) {
	prev := localFirstWait
	localFirstWait = 10 * time.Millisecond
	t.Cleanup(func() { localFirstWait = prev })
	c, r := localFirstClient(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, boxReply) })
	release, err := r.acquireLocal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := c.Chat(context.Background(), assignReq()); err != nil || got == "box" {
		t.Fatalf("no slot: %q %v, want Claude", got, err)
	}
	release()
	if got, _, err := c.Chat(context.Background(), assignReq()); err != nil || got != "box" {
		t.Fatalf("slot free: %q %v, want the box", got, err)
	}
}

// Claude takes a complete reply the caller cannot read; the box still serves.
func TestLocalFirstUnusableContent(t *testing.T) {
	c, r := localFirstClient(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, boxReply) })
	notBox := assignReq()
	notBox.Usable = func(s string) bool { return s != "box" }
	wantsJSON := assignReq()
	wantsJSON.ResponseFormat = &ResponseFormat{Type: "json_object"}
	for name, req := range map[string]ChatRequest{"caller": notBox, "not JSON": wantsJSON} {
		if got, _, err := c.Chat(context.Background(), req); err != nil || got == "box" {
			t.Errorf("%s: %q %v, want Claude", name, got, err)
		}
	}
	if r.skips.skipped(EndpointLocal) {
		t.Error("the box answered: it is not away")
	}
}

// After the skip one call probes the box, and a box that is back serves again.
func TestLocalFirstReturnsToTheBox(t *testing.T) {
	var up atomic.Bool
	c, r := localFirstClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, boxReply)
	})
	if got, _, err := c.Chat(context.Background(), assignReq()); err != nil || got == "box" {
		t.Fatalf("box away: %q %v", got, err)
	}
	up.Store(true)
	if got, _, _ := c.Chat(context.Background(), assignReq()); got == "box" {
		t.Fatal("the box must be skipped until the end of the wait")
	}
	r.skips.mu.Lock()
	r.skips.m[EndpointLocal].until = time.Now().Add(-time.Second)
	r.skips.mu.Unlock()
	for range 2 {
		if got, _, err := c.Chat(context.Background(), assignReq()); err != nil || got != "box" {
			t.Fatalf("box back: %q %v", got, err)
		}
	}
}

// A caller that gives up gets its own error: no Claude call, no skip.
func TestLocalFirstCancelled(t *testing.T) {
	stop := make(chan struct{})
	c, r := localFirstClient(t, func(_ http.ResponseWriter, req *http.Request) {
		select {
		case <-req.Context().Done():
		case <-stop:
		}
	})
	defer close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if got, _, err := c.Chat(ctx, assignReq()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %q %v, want the end of the caller's context", got, err)
	}
	if r.skips.skipped(EndpointLocal) {
		t.Error("a cancelled call says nothing of the box")
	}
}

func TestApplyLocalFirst(t *testing.T) {
	claude := func() *Routing {
		return ClaudeRouting(EndpointClaudeTeam, &ClaudeTeamEndpoint{}, "claude-sonnet-5-5")
	}
	r := claude()
	if err := r.applyLocalFirst(""); err != nil {
		t.Fatal(err)
	}
	for _, task := range AllTasks {
		if got, want := r.Route(task), claude().Route(task); got != want {
			t.Errorf("off: task %s: got %v, want %v", task, got, want)
		}
	}
	if err := r.applyLocalFirst("detect,stance-assign,detect"); err != nil {
		t.Fatal(err)
	}
	setRouting(t, r)
	if got, want := r.Route(TaskDetect), (Route{EndpointLocal, "claude-sonnet-5-5", EffortMedium, EndpointClaudeTeam}); got != want {
		t.Errorf("detect: got %v, want %v", got, want)
	}
	if r.UsesLocal() || ExtractionApart() {
		t.Error("a route with Claude behind it needs no probe, and the extraction still depends on Claude")
	}
	if got := PerCall(TaskDetect, 4); got != 1 {
		t.Errorf("the box judges %d pairs per call, want 1", got)
	}
	r.Tasks[TaskExtract] = Route{Endpoint: EndpointLocal}
	if !ExtractionApart() {
		t.Error("the extraction on the box alone runs apart from the stances")
	}
	for spec, r := range map[string]*Routing{"verify": claude(), "stance-label": claude(), "nope": claude(), "detect": localRouting()} {
		if err := r.applyLocalFirst(spec); err == nil {
			t.Errorf("%q on %v must fail", spec, r.Default)
		}
	}
}
