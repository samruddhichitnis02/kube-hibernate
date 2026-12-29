// Package router is the OpenAI-compatible gateway in front of all models.
//
// For each request it asks the operator for a lease. That call returns when
// the model is HOT, so a request for a sleeping or stopped model is simply
// held. Then the request is forwarded and the answer is streamed back.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kube-hibernate/internal/leaseapi"
	"kube-hibernate/internal/tier"
)

const (
	maxBody    = 8 << 20
	maxRetries = 4
)

// Leaser is implemented by leaseapi.Client.
type Leaser interface {
	Acquire(ctx context.Context, model, exclude string) (tier.Grant, func(), error)
	Models(ctx context.Context) ([]string, error)
}

// Router implements http.Handler.
type Router struct {
	leases      Leaser
	upstream    *http.Client
	waitTimeout time.Duration
	m           *metrics
	mux         *http.ServeMux
}

type metrics struct {
	requests *prometheus.CounterVec
	retries  *prometheus.CounterVec
	ttft     *prometheus.HistogramVec
	total    *prometheus.HistogramVec
	queued   *prometheus.HistogramVec
	inflight *prometheus.GaugeVec
}

var buckets = []float64{.01, .025, .05, .1, .2, .3, .5, .75, 1, 1.5, 2.5, 5, 10, 20, 30, 45, 60, 90, 120, 180}

func newMetrics(reg prometheus.Registerer) *metrics {
	hist := func(name, help string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets}, []string{"model", "tier"})
	}
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kh_router_requests_total", Help: "Finished requests by HTTP status code. Code 'aborted' is a broken stream."}, []string{"model", "code"}),
		retries:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kh_router_retries_total", Help: "Requests sent again because a replica failed before answering."}, []string{"model"}),
		ttft:     hist("kh_router_ttft_seconds", "Arrival to first response byte, by the tier the model was in."),
		total:    hist("kh_router_request_seconds", "Arrival to last response byte."),
		queued:   hist("kh_router_queue_seconds", "Time a request was held before a HOT replica was available."),
		inflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "kh_router_inflight", Help: "Requests inside the router, held or running."}, []string{"model"}),
	}
	reg.MustRegister(m.requests, m.retries, m.ttft, m.total, m.queued, m.inflight)
	return m
}

// New returns a router. waitTimeout limits how long a request may be held.
func New(l Leaser, waitTimeout time.Duration, reg prometheus.Registerer) *Router {
	rt := &Router{leases: l, waitTimeout: waitTimeout, m: newMetrics(reg), mux: http.NewServeMux(),
		upstream: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64, IdleConnTimeout: 30 * time.Second}}}
	// Only these paths exist. vLLM's sleep endpoints can not be reached through the router.
	rt.mux.HandleFunc("POST /v1/chat/completions", rt.proxy)
	rt.mux.HandleFunc("POST /v1/completions", rt.proxy)
	rt.mux.HandleFunc("GET /v1/models", rt.models)
	rt.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	return rt
}

func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) { rt.mux.ServeHTTP(w, r) }

func apiError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg, "type": http.StatusText(code), "code": code}})
}

func (rt *Router) models(w http.ResponseWriter, r *http.Request) {
	names, err := rt.leases.Models(r.Context())
	if err != nil {
		apiError(w, http.StatusBadGateway, err.Error())
		return
	}
	data := []map[string]string{}
	for _, n := range names {
		data = append(data, map[string]string{"id": n, "object": "model", "owned_by": "kube-hibernate"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

func (rt *Router) proxy(w http.ResponseWriter, r *http.Request) {
	arrived := time.Now()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		apiError(w, http.StatusRequestEntityTooLarge, "request body is too large or unreadable")
		return
	}
	var head struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &head) != nil || head.Model == "" {
		apiError(w, http.StatusBadRequest, `the body must be JSON with a "model" field`)
		return
	}
	model, label := head.Model, head.Model
	inflight := rt.m.inflight.WithLabelValues(label)
	inflight.Inc()
	defer inflight.Dec()

	waitCtx, cancel := context.WithTimeout(r.Context(), rt.waitTimeout)
	defer cancel()
	exclude := ""
	for attempt := 0; ; attempt++ {
		grant, release, err := rt.acquire(waitCtx, model, exclude)
		if err != nil {
			code, msg := rt.leaseError(r, err)
			if code == http.StatusNotFound {
				label = "unknown" // do not let clients create metric labels
				rt.m.inflight.DeleteLabelValues(model)
			}
			rt.m.requests.WithLabelValues(label, strconv.Itoa(code)).Inc()
			apiError(w, code, msg)
			return
		}
		rt.m.queued.WithLabelValues(label, grant.Tier).Observe(time.Since(arrived).Seconds())
		done, err := rt.forward(w, r, body, label, grant, arrived, attempt)
		release()
		if done {
			return
		}
		slog.Warn("replica failed before answering", "model", model, "replica", grant.Replica, "attempt", attempt, "err", err)
		if attempt >= maxRetries {
			rt.m.requests.WithLabelValues(label, "502").Inc()
			apiError(w, http.StatusBadGateway, "the model server failed repeatedly")
			return
		}
		rt.m.retries.WithLabelValues(label).Inc()
		exclude = grant.Replica
	}
}

// acquire also rides out a short operator restart.
func (rt *Router) acquire(ctx context.Context, model, exclude string) (tier.Grant, func(), error) {
	for {
		g, release, err := rt.leases.Acquire(ctx, model, exclude)
		var se *leaseapi.StatusError
		if err == nil || errors.As(err, &se) || ctx.Err() != nil {
			return g, release, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (rt *Router) leaseError(r *http.Request, err error) (int, string) {
	var se *leaseapi.StatusError
	switch {
	case r.Context().Err() != nil:
		return 499, "client closed the request"
	case errors.As(err, &se):
		return se.Code, se.Msg
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "timed out while waiting for the model to become ready"
	default:
		return http.StatusBadGateway, err.Error()
	}
}

// forward sends the request to one replica. done=false means that nothing was
// sent to the client yet, so the request can safely be tried on another replica.
func (rt *Router) forward(w http.ResponseWriter, r *http.Request, body []byte, label string, g tier.Grant, arrived time.Time, attempt int) (done bool, err error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, g.Endpoint+r.URL.Path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := rt.upstream.Do(req)
	if err != nil {
		return rt.clientGone(r, label), err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return false, fmt.Errorf("replica answered %s", resp.Status)
	}

	// Read the first bytes before committing to this replica.
	buf := make([]byte, 32<<10)
	n, rerr := resp.Body.Read(buf)
	if n == 0 && rerr != nil && rerr != io.EOF {
		return rt.clientGone(r, label), rerr
	}
	rt.m.ttft.WithLabelValues(label, g.Tier).Observe(time.Since(arrived).Seconds())
	h := w.Header()
	h.Set("Content-Type", resp.Header.Get("Content-Type"))
	h.Set("X-KH-Tier", g.Tier)
	h.Set("X-KH-Replica", g.Replica)
	h.Set("X-KH-Retries", strconv.Itoa(attempt))
	h.Set("X-KH-Queue-Ms", strconv.FormatFloat(g.QueuedMs, 'f', 1, 64))
	if g.Wake != nil {
		h.Set("X-KH-Wake-Id", g.Wake.ID)
		h.Set("X-KH-Room-Ms", strconv.FormatFloat(g.Wake.RoomMs, 'f', 1, 64))
		h.Set("X-KH-Wake-Ms", strconv.FormatFloat(g.Wake.WakeMs, 'f', 1, 64))
	}
	w.WriteHeader(resp.StatusCode)
	flush := http.NewResponseController(w)
	for {
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				rt.m.requests.WithLabelValues(label, "499").Inc()
				return true, werr
			}
			_ = flush.Flush()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if !rt.clientGone(r, label) {
				rt.m.requests.WithLabelValues(label, "aborted").Inc()
				slog.Warn("stream broke after the first bytes", "model", label, "replica", g.Replica, "err", rerr)
			}
			panic(http.ErrAbortHandler) // let the client see a broken connection, not a short answer
		}
		n, rerr = resp.Body.Read(buf)
	}
	rt.m.total.WithLabelValues(label, g.Tier).Observe(time.Since(arrived).Seconds())
	rt.m.requests.WithLabelValues(label, strconv.Itoa(resp.StatusCode)).Inc()
	return true, nil
}

func (rt *Router) clientGone(r *http.Request, label string) bool {
	if r.Context().Err() == nil {
		return false
	}
	rt.m.requests.WithLabelValues(label, "499").Inc()
	return true
}
