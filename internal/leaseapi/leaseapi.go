// Package leaseapi is the internal HTTP protocol between router and operator.
//
// The router sends GET /internal/acquire?model=X. The operator answers when the
// model is HOT and then keeps the response open. The lease lives exactly as
// long as this connection: when the router closes it, or crashes, the replica
// is free again. No lease can leak and no heartbeat is needed.
package leaseapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"kube-hibernate/internal/tier"
)

// Backend is the part of tier.Manager that the API exposes.
type Backend interface {
	Acquire(ctx context.Context, model, exclude string) (*tier.Lease, error)
	Snapshot() []tier.Status
	Events(after int) []tier.Event
	Models() []string
}

// Handler serves the internal API. It must only be reachable inside the cluster.
func Handler(b Backend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/acquire", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		l, err := b.Acquire(r.Context(), q.Get("model"), q.Get("exclude"))
		if err != nil {
			http.Error(w, err.Error(), statusOf(err))
			return
		}
		defer l.Release()
		w.Header().Set("Content-Type", "application/json")
		if json.NewEncoder(w).Encode(l.Grant) != nil {
			return
		}
		if http.NewResponseController(w).Flush() != nil {
			return
		}
		<-r.Context().Done()
	})
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /internal/state", func(w http.ResponseWriter, _ *http.Request) { reply(w, b.Snapshot()) })
	mux.HandleFunc("GET /internal/models", func(w http.ResponseWriter, _ *http.Request) { reply(w, b.Models()) })
	mux.HandleFunc("GET /internal/events", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		reply(w, b.Events(after))
	})
	return mux
}

func statusOf(err error) int {
	switch {
	case errors.Is(err, tier.ErrUnknownModel):
		return http.StatusNotFound
	case errors.Is(err, tier.ErrRejected):
		return http.StatusServiceUnavailable
	case errors.Is(err, tier.ErrQueueFull):
		return http.StatusTooManyRequests
	default:
		return http.StatusGatewayTimeout
	}
}

// StatusError is an answer other than 200 from the operator.
type StatusError struct {
	Code int
	Msg  string
}

func (e *StatusError) Error() string { return fmt.Sprintf("operator: %d: %s", e.Code, e.Msg) }

// Client is used by the router.
type Client struct {
	Base string
	HTTP *http.Client
}

// Acquire blocks until the model is HOT. Call release when the request is finished.
func (c *Client) Acquire(ctx context.Context, model, exclude string) (tier.Grant, func(), error) {
	// The lease must outlive ctx's use as a wait limit, so it gets its own cancel.
	lctx, release := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, release)
	fail := func(err error) (tier.Grant, func(), error) {
		stop()
		release()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return tier.Grant{}, nil, err
	}
	u := c.Base + "/internal/acquire?" + url.Values{"model": {model}, "exclude": {exclude}}.Encode()
	req, err := http.NewRequestWithContext(lctx, http.MethodGet, u, nil)
	if err != nil {
		return fail(err)
	}
	resp, err := c.HTTP.Do(req) //nolint:bodyclose // the open body is the lease; release closes it
	if err != nil {
		return fail(err)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		return fail(&StatusError{resp.StatusCode, string(msg)})
	}
	line, err := bufio.NewReader(resp.Body).ReadBytes('\n')
	if err != nil {
		_ = resp.Body.Close()
		return fail(err)
	}
	var g tier.Grant
	if err := json.Unmarshal(line, &g); err != nil {
		_ = resp.Body.Close()
		return fail(err)
	}
	if !stop() { // ctx ended at the same moment
		_ = resp.Body.Close()
		return fail(ctx.Err())
	}
	return g, func() { release(); _ = resp.Body.Close() }, nil
}

// Models lists the known model names.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/internal/models", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out []string
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
