// Package vllm is a small client for the vLLM endpoints the operator needs.
// The sleep endpoints exist only with VLLM_SERVER_DEV_MODE=1 and
// --enable-sleep-mode; see docs/VLLM_FLAGS.md for how they were verified.
package vllm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Client talks to vLLM servers. The zero value is not usable; call New.
type Client struct{ hc *http.Client }

// New returns a client with the given per-call timeout.
func New(timeout time.Duration) *Client { return &Client{hc: &http.Client{Timeout: timeout}} }

func (c *Client) call(ctx context.Context, method, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s: %.200s", method, url, resp.Status, body)
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

// Health succeeds when the server is up.
func (c *Client) Health(ctx context.Context, base string) error {
	return c.call(ctx, http.MethodGet, base+"/health", nil)
}

// Sleep moves the weights to CPU RAM and drops the KV cache (level 1).
// mode=wait lets running requests finish; the default would abort them.
func (c *Client) Sleep(ctx context.Context, base string) error {
	return c.call(ctx, http.MethodPost, base+"/sleep?level=1&mode=wait", nil)
}

// Wake moves the weights back to the GPU.
func (c *Client) Wake(ctx context.Context, base string) error {
	return c.call(ctx, http.MethodPost, base+"/wake_up", nil)
}

// IsSleeping reports the current state.
func (c *Client) IsSleeping(ctx context.Context, base string) (bool, error) {
	var v struct {
		IsSleeping bool `json:"is_sleeping"`
	}
	err := c.call(ctx, http.MethodGet, base+"/is_sleeping", &v)
	return v.IsSleeping, err
}
