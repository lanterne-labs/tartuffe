package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"digital-mirror/backend/metrics"

	"github.com/rs/zerolog/log"
)

// Client is a BaseLLMClient bound to one chat-completions endpoint: the full
// URL, the key and the default model. Build one with Config.NewClient or
// NewClientFromEnv.
type Client struct {
	*BaseLLMClient
	URL   string // full chat-completions URL
	Key   string
	Model string
}

// Chat sends one chat-completion request (req.Model defaults to c.Model when
// empty) and returns the first choice's content, untrimmed, together with the
// decoded envelope. The transport, retry, failover, logging and metrics are
// exactly DoRequest's; on top of it Chat fails on an undecodable body, an error
// envelope, and a reply with no choices or empty content. resp is non-nil
// whenever the body decoded, so callers can read usage and finish_reason even
// when the guards fail. When req.Task thinks (task.go), Chat turns thinking
// on with a thinking budget on top of MaxTokens. When req asks for a JSON object, the content comes
// back without a Markdown code fence: some models (Qwen3.8 on llama.cpp)
// wrap the object in ```json even in JSON mode, and a caller must not have to
// know it. The active routing (SetRouting) chooses the endpoint of each call
// from req.Task: on a route that is not local, that endpoint answers the
// call instead, with the Claude settings of the route, and the fallback of
// the route answers when that endpoint is unavailable (Routing.call). A
// routed call counts in the LLM request metrics under the model of its route,
// as DoRequest counts a local call.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (string, *ChatResponse, error) {
	r := activeRouting()
	rt := r.Route(req.Task)
	if rt.Endpoint == EndpointLocal && rt.Fallback != "" {
		return c.localFirst(ctx, r, req, rt)
	}
	if rt.Endpoint != EndpointLocal {
		start := time.Now()
		content, resp, err := r.call(ctx, req, rt)
		metrics.ObserveLLMRequest("chat", rt.Model, time.Since(start), err)
		return content, resp, err
	}
	payload, err := c.localPayload(req)
	if err != nil {
		return "", nil, err
	}
	release, err := r.acquireLocal(ctx)
	if err != nil {
		return "", nil, err
	}
	body, err := func() ([]byte, error) {
		defer release()
		return c.DoRequest(ctx, c.URL, c.Key, payload)
	}()
	if err != nil {
		return "", nil, err
	}
	return decodeLocalReply(req, body)
}

// localPayload is the body of req for the local server: the default model and
// the thinking of the task.
func (c *Client) localPayload(req ChatRequest) ([]byte, error) {
	if req.Model == "" {
		req.Model = c.Model
	}
	applyThinking(&req)
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal chat request: %w", err)
	}
	return payload, nil
}

// decodeLocalReply reads the reply body of the local server to req.
func decodeLocalReply(req ChatRequest, body []byte) (string, *ChatResponse, error) {
	var resp ChatResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", nil, fmt.Errorf("decode chat response: %w (raw: %s)", err, outputSnippet(string(body)))
	}
	if resp.Error != nil {
		return "", &resp, fmt.Errorf("chat API error: [%s] %s - %s", resp.Error.Code, resp.Error.Type, outputSnippet(resp.Error.Message))
	}
	if len(resp.Choices) == 0 || resp.Choices[0].Message.Content == "" {
		return "", &resp, fmt.Errorf("chat API returned no content (raw: %s)", outputSnippet(string(body)))
	}
	if resp.Choices[0].FinishReason == "length" {
		// The reply hit MaxTokens: a JSON or verdict line is probably cut.
		// The caller's parse error follows; this names the cause.
		log.Warn().Str("task", string(req.Task)).Int("max_tokens", req.MaxTokens).
			Int("completion_tokens", resp.Usage.CompletionTokens).
			Msg("LLM reply truncated at max_tokens")
	}
	content := resp.Choices[0].Message.Content
	if req.wantsJSON() {
		content = StripJSONCodeFence(content)
		if content == "" {
			return "", &resp, fmt.Errorf("chat API returned an empty code fence (raw: %s)", outputSnippet(string(body)))
		}
	}
	return content, &resp, nil
}
