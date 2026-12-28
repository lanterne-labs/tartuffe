package llm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"digital-mirror/backend/metrics"

	"github.com/cenkalti/backoff/v4"
	"github.com/rs/zerolog/log"
)

// localFirstRetryDelay is the pause before the one retry of a local-first call.
// Variable so tests can shrink it.
var localFirstRetryDelay = 5 * time.Second

// localFirstTimeout bounds a local-first call with its retry: the load of a
// cold model can end the first try at the 100 s cut of Cloudflare, and the
// second then finds the model loaded.
const localFirstTimeout = 210 * time.Second

// localFirst sends req to the local endpoint, and to the Claude route behind rt
// when the box gives no usable answer: it is away, it refuses the request, or
// its reply is empty or cut. A box that is away is skipped by the next calls
// (endpointSkips), so an outage costs one failed call per unknownResetSkip and
// not one per call. It never goes to OpenRouter: only the model of the box was
// measured for these tasks. An error is Claude's, or the end of ctx.
func (c *Client) localFirst(ctx context.Context, r *Routing, req ChatRequest, rt Route) (string, *ChatResponse, error) {
	content, resp, err := c.tryLocal(ctx, r, req)
	if err == nil || ctx.Err() != nil {
		return content, resp, err
	}
	if !errors.Is(err, errLocalSkipped) {
		log.Warn().Err(err).Str("task", string(req.Task)).Msg("The local model gave no usable answer: Claude takes the call")
	}
	claude := Route{Endpoint: rt.Fallback, Model: rt.Model, Effort: rt.Effort, Fallback: r.Default.Fallback}
	start := time.Now()
	content, resp, err = r.call(ctx, req, claude)
	metrics.ObserveLLMRequest("chat", claude.Model, time.Since(start), err)
	return content, resp, err
}

// errLocalSkipped marks a call that did not try the box, known to be away.
var errLocalSkipped = errors.New("local endpoint skipped")

// tryLocal sends req to the local endpoint alone, in one of its slots.
func (c *Client) tryLocal(ctx context.Context, r *Routing, req ChatRequest) (string, *ChatResponse, error) {
	// Before the wait for a slot: another task may hold it on a dead box.
	if r.skips.skipped(EndpointLocal) {
		return "", nil, errLocalSkipped
	}
	payload, err := c.localPayload(req)
	if err != nil {
		return "", nil, err
	}
	release, err := r.acquireLocal(ctx)
	if err != nil {
		return "", nil, err
	}
	defer release()
	// Again with the slot: the box may have failed during the wait.
	try, tok, _ := r.skips.try(EndpointLocal)
	if !try {
		return "", nil, errLocalSkipped
	}
	if tok.probe {
		defer r.skips.release(EndpointLocal, tok)
	}

	callCtx, cancel := context.WithTimeout(ctx, localFirstTimeout)
	defer cancel()
	bo := backoff.WithContext(backoff.WithMaxRetries(backoff.NewConstantBackOff(localFirstRetryDelay), 1), callCtx)
	start := time.Now()
	body, err := c.sendWithBackoff(callCtx, bo, "primary", c.URL, c.Key, c.primaryHeaders, payload)
	metrics.ObserveLLMRequest("chat", "", time.Since(start), err)
	if err != nil && ctx.Err() == nil && IsEndpointOutage(err) { // a caller that gave up says nothing of the box
		err = &UnavailableError{Endpoint: EndpointLocal, Err: fmt.Errorf("%w: %w", ErrUnavailable, err)}
	}
	r.skips.record(ctx, EndpointLocal, tok, err)
	if err != nil {
		return "", nil, err
	}
	content, resp, err := decodeLocalReply(req, body)
	if err == nil && resp.Choices[0].FinishReason == "length" {
		err = errors.New("the reply of the local model was cut at max_tokens")
	}
	return content, resp, err
}
