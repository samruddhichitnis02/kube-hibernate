// Package coldstart splits a cold start into phases using the timestamps of
// Kubernetes events and of vLLM's own log lines.
package coldstart

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Phase names, in order. The first token is measured by the client, not here.
const (
	Scheduling     = "scheduling"      // pod created -> node chosen
	ContainerStart = "container_start" // node chosen -> first line of the container
	ProcessInit    = "process_init"    // Python imports, config, engine process spawn
	WeightLoading  = "weight_loading"  // vLLM "Model loading took"
	EngineInit     = "engine_init"     // KV cache, torch.compile, CUDA graph capture
	ServerReady    = "server_ready"    // API server up and /health answers
)

// StartedMarker is printed by the pod's command just before vLLM starts.
const StartedMarker = "KH_PHASE container_started"

var (
	// vLLM 0.36 logs no line when loading begins, but the end line has the duration.
	loadEnd   = regexp.MustCompile(`Model loading took .* and ([0-9.]+) seconds`)
	engineEnd = regexp.MustCompile(`init engine \(.*\) took`)
)

// Tracker collects the moments of one cold start. It is safe for concurrent use.
type Tracker struct {
	mu                                                            sync.Mutex
	created, scheduled, started, loading, loaded, engine, readyAt time.Time
	tail                                                          []string
}

// Created marks the creation of the pod.
func (t *Tracker) Created(at time.Time) { t.set(&t.created, at) }

// Scheduled marks the moment the pod got a node.
func (t *Tracker) Scheduled(at time.Time) { t.set(&t.scheduled, at) }

// Ready marks the first successful health check.
func (t *Tracker) Ready(at time.Time) { t.set(&t.readyAt, at) }

func (t *Tracker) set(p *time.Time, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.IsZero() {
		*p = at
	}
}

// Line consumes one log line that starts with an RFC 3339 timestamp,
// as returned by the Kubernetes log API with timestamps=true.
func (t *Tracker) Line(line string) {
	stamp, text, ok := strings.Cut(line, " ")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if !ok || err != nil {
		return
	}
	switch m := loadEnd.FindStringSubmatch(text); {
	case strings.Contains(text, StartedMarker):
		t.set(&t.started, at)
	case m != nil:
		sec, _ := strconv.ParseFloat(m[1], 64)
		t.set(&t.loading, at.Add(-time.Duration(sec*float64(time.Second))))
		t.set(&t.loaded, at)
	case engineEnd.MatchString(text):
		t.set(&t.engine, at)
	}
	t.mu.Lock()
	t.tail = append(t.tail, text)
	if len(t.tail) > 15 {
		t.tail = t.tail[1:]
	}
	t.mu.Unlock()
}

// Tail returns the last log lines, for error messages.
func (t *Tracker) Tail() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.tail, "\n")
}

// Complete reports if every log marker was seen.
func (t *Tracker) Complete() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.engine.IsZero()
}

// Phases returns seconds per phase. A phase with a missing edge is left out.
func (t *Tracker) Phases() map[string]float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]float64{}
	add := func(name string, from, to time.Time) {
		if !from.IsZero() && !to.IsZero() {
			out[name] = max(0, to.Sub(from).Seconds())
		}
	}
	add(Scheduling, t.created, t.scheduled)
	add(ContainerStart, t.scheduled, t.started)
	add(ProcessInit, t.started, t.loading)
	add(WeightLoading, t.loading, t.loaded)
	add(EngineInit, t.loaded, t.engine)
	add(ServerReady, t.engine, t.readyAt)
	return out
}
