package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// TokenEnv is the environment variable the worker takes its run token from.
// Not a flag: a process's command line is readable by anyone on the node
// (ps), its environment only by its own user, see HideFromChecks.
const TokenEnv = "AGENTIC_CI_RUN_TOKEN" //nolint:gosec // the name of the variable, not a token

// Reporter sends a Result to the control plane: POST URL with the run token.
type Reporter struct {
	URL    string
	Token  string
	Client *http.Client
	// Backoff is the wait before the first retry; it doubles with each.
	Backoff time.Duration
}

// errPermanent marks a response that a retry won't change.
var errPermanent = errors.New("permanent")

// Report sends res and retries on network errors and 5xx until ctx ends. A
// 4xx is final: the token is wrong, or the run is already finished (409),
// and sending again gets the same answer.
func (r *Reporter) Report(ctx context.Context, res Result) error {
	body, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	wait := r.Backoff
	for attempt := 1; ; attempt++ {
		err := r.post(ctx, body)
		if err == nil || errors.Is(err, errPermanent) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("attempt %d: %w (gave up: %w)", attempt, err, context.Cause(ctx))
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func (r *Reporter) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: %w", errPermanent, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.Token)
	resp, err := r.Client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))

	switch resp.StatusCode / 100 {
	case 2:
		return nil
	case 4:
		return fmt.Errorf("%w: %s: %s", errPermanent, resp.Status, bytes.TrimSpace(msg))
	default:
		return fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(msg))
	}
}
