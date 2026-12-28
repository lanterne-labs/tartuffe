package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

// localFirstWait is the longest a local-first call waits for a slot of the box;
// then Claude, which is free meanwhile, takes it. A call takes the box about 4
// seconds, so the lanes of the seats normally get their turn within it.
// Variable so tests can shrink it.
var localFirstWait = 90 * time.Second

// localBadRepliesMax is how many unreadable replies in a row make the box count
// as away: a login page or an error in place of a completion.
const localBadRepliesMax = 3

// localFirst sends req to the local endpoint, and to the Claude route behind rt
// when the box gives no usable answer: it is away or busy for too long, it
// refuses the request, or its reply is empty, cut or not what the caller can
// read. A box that is away is skipped by the next calls
// (endpointSkips), so an outage costs one failed call per unknownResetSkip and
// not one per call. It never goes to OpenRouter: only the model of the box was
// measured for these tasks. An error is Claude's, or the end of ctx.
func (c *Client) localFirst(ctx context.Context, r *Routing, req ChatRequest, rt Route) (string, *ChatResponse, error) {
	content, resp, err := c.tryLocal(ctx, r, req)
	if err == nil || ctx.Err() != nil {
		return content, resp, err
	}
	if !errors.Is(err, errLocalSkipped) {
		log.Warn().Str("error", outputSnippet(err.Error())).Str("task", string(req.Task)).Msg("The local model gave no usable answer: Claude takes the call")
	}
	claude := Route{Endpoint: rt.Fallback, Model: rt.Model, Effort: rt.Effort, Fallback: r.Default.Fallback}
	start := time.Now()
	content, resp, err = r.call(ctx, req, claude)
	metrics.ObserveLLMRequest("chat", claude.Model, time.Since(start), err)
	return content, resp, err
}

// errLocalSkipped marks a call that did not try the box, known to be away.
var errLocalSkipped = errors.New("local endpoint skipped")

// boxRefusesAll reports whether err is the refusal of the box itself and not of
// one request: an expired access key, or no such model or address.
func boxRefusesAll(err error) bool {
	var ce *ClientError
	if !errors.As(err, &ce) {
		return false
	}
	switch ce.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// usable reports whether the caller of req can read content.
func usable(req ChatRequest, content string) bool {
	if req.wantsJSON() && !json.Valid([]byte(content)) {
		return false
	}
	return req.Usable == nil || req.Usable(content)
}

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
	waitCtx, stopWait := context.WithTimeout(ctx, localFirstWait)
	release, err := r.acquireLocal(waitCtx)
	stopWait()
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
	away := err != nil && (IsEndpointOutage(err) || boxRefusesAll(err))
	var content string
	var resp *ChatResponse
	if err == nil {
		if content, resp, err = decodeLocalReply(req, body); err != nil {
			// One bad reply can be the request's fault, but not that of a
			// probe: the box must show that it is back.
			away = r.localBadReplies.Add(1) >= localBadRepliesMax || tok.probe
		} else {
			r.localBadReplies.Store(0)
		}
	}
	if away && ctx.Err() == nil { // a caller that gave up says nothing of the box
		r.localBadReplies.Store(0)
		err = &UnavailableError{Endpoint: EndpointLocal, Err: fmt.Errorf("%w: %w", ErrUnavailable, err)}
	}
	r.skips.record(ctx, EndpointLocal, tok, err)
	switch {
	case err != nil:
		return "", nil, err
	case resp.Choices[0].FinishReason == "length":
		return "", nil, errors.New("the reply of the local model was cut at max_tokens")
	case !usable(req, content):
		return "", nil, fmt.Errorf("the caller cannot read the reply of the local model: %s", outputSnippet(content))
	}
	return content, resp, nil
}
