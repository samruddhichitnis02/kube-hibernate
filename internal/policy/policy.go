// Package policy decides which models should be HOT, WARM or COLD.
//
// Decide is a pure function: it gets a snapshot of the world and returns the
// moves to make now. It does no I/O and keeps no memory, so every rule can be
// unit tested. The rules are numbered; each Action carries the rule that made it.
package policy

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// State is the tier of one replica, or the transition it is in.
type State string

// The tiers and the transitions between them.
const (
	Cold     State = "Cold"
	Starting State = "Starting" // Cold -> Hot
	Hot      State = "Hot"
	Sleeping State = "Sleeping" // Hot -> Warm
	Warm     State = "Warm"
	Waking   State = "Waking"   // Warm -> Hot
	Stopping State = "Stopping" // any -> Cold
)

// Mode selects one of the compared policies.
type Mode string

const (
	// ModeTiered is HOT/WARM/COLD.
	ModeTiered Mode = "tiered"
	// ModeScaleToZero stops idle models completely; there is no WARM.
	ModeScaleToZero Mode = "scale-to-zero"
	// ModeSwap keeps models HOT until another model needs the memory, then stops them.
	ModeSwap Mode = "swap"
	// ModeAlwaysOn keeps the models that fit HOT forever and rejects the others.
	ModeAlwaysOn Mode = "always-on"
)

// Config holds the cluster-wide knobs.
type Config struct {
	Mode         Mode
	GPUBudgetMiB int
	RAMBudgetMiB int
	// MinHot protects a busy HOT replica from eviction for this long.
	MinHot time.Duration
	// MaxStarts limits parallel cold starts, which are CPU heavy.
	MaxStarts int
	// PopularRate (requests/minute): at or above it, HotIdle is multiplied by PopularFactor.
	PopularRate   float64
	PopularFactor float64
}

// Replica is one pod of a model.
type Replica struct {
	ID       string
	State    State
	Since    time.Time // when State was entered
	LastUsed time.Time
	InFlight int
	Draining bool // gets no new requests
	Outdated bool // runs an old revision
	FromWarm bool // while Stopping: it was WARM, so it holds only WarmMiB
}

// Model is one ModelDeployment plus its live demand.
type Model struct {
	Name           string
	Priority       int
	HotMiB         int // GPU memory of a HOT replica
	WarmMiB        int // GPU memory a WARM replica still holds
	RAMMiB         int // CPU RAM of any live replica
	Min, Max       int
	TargetInFlight int
	HotIdle        time.Duration
	WarmIdle       time.Duration
	Waiting        int       // requests held by the router for this model
	OldestWait     time.Time // arrival of the oldest held request
	Rate           float64   // requests per minute over the recent window
	Replicas       []Replica
}

// Kind is what to do with a replica.
type Kind string

// The possible moves.
const (
	Start Kind = "Start" // COLD -> HOT, creates a pod
	Wake  Kind = "Wake"  // WARM -> HOT
	Sleep Kind = "Sleep" // HOT -> WARM
	Stop  Kind = "Stop"  // HOT or WARM -> COLD, deletes the pod
	Drain Kind = "Drain" // stop sending requests to a busy HOT replica
)

// Action is one move, with the rule that caused it.
type Action struct {
	Kind    Kind
	Model   string
	Replica string // empty for Start
	Rule    string
	Reason  string
}

// GPUMiB is the GPU memory a replica holds, counting a transition at its larger end.
func GPUMiB(m *Model, r *Replica) int {
	switch {
	case r.State == Warm, r.State == Stopping && r.FromWarm:
		return m.WarmMiB
	case r.State == Cold:
		return 0
	default:
		return m.HotMiB
	}
}

// world is the mutable working copy used during one Decide call.
type world struct {
	cfg     Config
	now     time.Time
	models  []*Model
	freeGPU int // free right now
	freeRAM int
	soonGPU int // will be freed by moves already in progress
	soonRAM int
	starts  int // cold starts in progress
	actions []Action
}

type candidate struct {
	m *Model
	r *Replica
}

// Decide returns the moves to make now. The input is not modified.
func Decide(cfg Config, in []Model, now time.Time) []Action {
	w := &world{cfg: cfg, now: now, freeGPU: cfg.GPUBudgetMiB, freeRAM: cfg.RAMBudgetMiB}
	for i := range in {
		m := in[i]
		m.Replicas = slices.Clone(m.Replicas)
		w.models = append(w.models, &m)
		for j := range m.Replicas {
			w.account(&m, &m.Replicas[j])
		}
	}
	sort.SliceStable(w.models, func(a, b int) bool { return w.models[a].Name < w.models[b].Name })

	w.finishDrains()   // R1
	w.retireOutdated() // R2
	w.serveDemand()    // R3
	w.rollOut()        // R4
	w.keepMinimum()    // R5
	w.scaleOut()       // R6
	w.idle()           // R7, R8
	return w.actions
}

func (w *world) account(m *Model, r *Replica) {
	w.freeGPU -= GPUMiB(m, r)
	if r.State != Cold {
		w.freeRAM -= m.RAMMiB
	}
	switch {
	case r.State == Stopping:
		w.soonGPU += GPUMiB(m, r)
		w.soonRAM += m.RAMMiB
	case r.State == Sleeping:
		w.soonGPU += m.HotMiB - m.WarmMiB
	case r.State == Starting:
		w.starts++
	case r.State == Hot && r.Draining && r.InFlight > 0:
		if r.Outdated || w.idleTarget() == Stop {
			w.soonGPU += m.HotMiB
			w.soonRAM += m.RAMMiB
		} else {
			w.soonGPU += m.HotMiB - m.WarmMiB
		}
	}
}

// idleTarget is where a model goes when it loses its HOT place.
func (w *world) idleTarget() Kind {
	if w.cfg.Mode == ModeTiered {
		return Sleep
	}
	return Stop
}

// emit records an action and updates the working copy.
func (w *world) emit(k Kind, m *Model, r *Replica, rule, format string, args ...any) {
	a := Action{Kind: k, Model: m.Name, Rule: rule, Reason: fmt.Sprintf(format, args...)}
	switch k {
	case Start:
		w.freeGPU -= m.HotMiB
		w.freeRAM -= m.RAMMiB
		w.starts++
		m.Replicas = append(m.Replicas, Replica{State: Starting, Since: w.now, LastUsed: w.now})
	case Wake:
		a.Replica = r.ID
		w.freeGPU -= m.HotMiB - m.WarmMiB
		r.State = Waking
	case Sleep:
		a.Replica = r.ID
		w.soonGPU += m.HotMiB - m.WarmMiB
		r.State = Sleeping
	case Stop:
		a.Replica = r.ID
		w.soonGPU += GPUMiB(m, r)
		w.soonRAM += m.RAMMiB
		r.FromWarm = r.State == Warm
		r.State = Stopping
	case Drain:
		a.Replica = r.ID
		r.Draining = true
		if w.idleTarget() == Stop || r.Outdated {
			w.soonGPU += m.HotMiB
			w.soonRAM += m.RAMMiB
		} else {
			w.soonGPU += m.HotMiB - m.WarmMiB
		}
	}
	w.actions = append(w.actions, a)
}

func count(m *Model, f func(*Replica) bool) (n int) {
	for i := range m.Replicas {
		if f(&m.Replicas[i]) {
			n++
		}
	}
	return n
}

func serving(r *Replica) bool { return r.State == Hot && !r.Draining }
func arriving(r *Replica) bool {
	return r.State == Starting || r.State == Waking
}

// leaving replicas are about to be WARM (or gone). Waiting for them is cheaper
// than starting a second copy of the model.
func leaving(r *Replica) bool {
	return !r.Outdated && (r.State == Sleeping || r.State == Hot && r.Draining)
}
func live(r *Replica) bool { return r.State != Cold && r.State != Stopping }

// R1: a draining replica whose last request finished moves down.
func (w *world) finishDrains() {
	for _, m := range w.models {
		for i := range m.Replicas {
			r := &m.Replicas[i]
			if r.State != Hot || !r.Draining || r.InFlight > 0 {
				continue
			}
			k := w.idleTarget()
			if r.Outdated {
				k = Stop
			}
			w.emit(k, m, r, "R1-drained", "last request finished")
		}
	}
}

// R2: WARM replicas of an old revision are useless; stop them.
func (w *world) retireOutdated() {
	for _, m := range w.models {
		for i := range m.Replicas {
			r := &m.Replicas[i]
			if r.State == Warm && r.Outdated {
				w.emit(Stop, m, r, "R2-outdated", "sleeping replica runs an old revision")
			}
		}
	}
}

// Pinned returns the models that always-on keeps HOT: by priority, as many as fit.
func Pinned(cfg Config, models []Model) map[string]bool {
	order := slices.Clone(models)
	sort.SliceStable(order, func(a, b int) bool {
		if order[a].Priority != order[b].Priority {
			return order[a].Priority > order[b].Priority
		}
		return order[a].Name < order[b].Name
	})
	gpu, ram, out := cfg.GPUBudgetMiB, cfg.RAMBudgetMiB, map[string]bool{}
	for _, m := range order {
		if m.HotMiB <= gpu && m.RAMMiB <= ram {
			gpu, ram = gpu-m.HotMiB, ram-m.RAMMiB
			out[m.Name] = true
		}
	}
	return out
}

// R3: a model with held requests and no HOT replica is activated, oldest wait first.
func (w *world) serveDemand() {
	if w.cfg.Mode == ModeAlwaysOn {
		return
	}
	var want []*Model
	for _, m := range w.models {
		if m.Waiting > 0 && count(m, serving) == 0 && count(m, arriving) == 0 && count(m, leaving) == 0 {
			want = append(want, m)
		}
	}
	sort.SliceStable(want, func(a, b int) bool { return want[a].OldestWait.Before(want[b].OldestWait) })
	for _, m := range want {
		w.activate(m, "R3-demand", fmt.Sprintf("%d held request(s)", m.Waiting), true)
	}
}

// activate wakes a WARM replica, or starts a new one, making room first if allowed.
// It returns true if the model is on its way, false if it can not get the memory.
func (w *world) activate(m *Model, rule, why string, evict bool) bool {
	var warm *Replica
	for i := range m.Replicas {
		if r := &m.Replicas[i]; r.State == Warm && !r.Outdated {
			warm = r
			break
		}
	}
	gpu, ram := m.HotMiB, m.RAMMiB
	if warm != nil {
		gpu, ram = m.HotMiB-m.WarmMiB, 0
	} else if w.starts >= w.cfg.MaxStarts {
		return false
	}

	if gpu <= w.freeGPU && ram <= max(w.freeRAM, 0) {
		if warm != nil {
			w.emit(Wake, m, warm, rule, "%s", why)
		} else {
			w.emit(Start, m, nil, rule, "%s", why)
		}
		return true
	}
	if !evict || !w.makeRoom(m, gpu, ram) {
		return false
	}
	if warm == nil {
		// Reserve the start slot too. Otherwise the next model in line would evict
		// someone now, although it can not start before this one is done.
		w.starts++
	}
	return true
}

// makeRoom frees memory for m. It emits nothing if the memory can not be found.
// Memory that is already being freed is counted first. It returns true if the
// memory is on its way; m is then activated in a later round.
func (w *world) makeRoom(m *Model, gpu, ram int) bool {
	type move struct {
		k Kind
		c candidate
	}
	var moves []move
	gGPU, gRAM := w.freeGPU+w.soonGPU, w.freeRAM+w.soonRAM
	warm, hot := w.victims(m)

	// CPU RAM first: only stopping a replica frees it, and idle WARM ones are cheapest.
	for len(warm) > 0 && gRAM < ram {
		c := warm[0]
		warm = warm[1:]
		moves = append(moves, move{Stop, c})
		gGPU, gRAM = gGPU+c.m.WarmMiB, gRAM+c.m.RAMMiB
	}
	// Then GPU memory: move HOT victims down, best victim first.
	for _, c := range hot {
		if gGPU >= gpu && gRAM >= ram {
			break
		}
		k := w.idleTarget()
		if gRAM < ram || c.r.Outdated {
			k = Stop
		}
		if k == Stop {
			gGPU, gRAM = gGPU+c.m.HotMiB, gRAM+c.m.RAMMiB
		} else {
			gGPU += c.m.HotMiB - c.m.WarmMiB
		}
		moves = append(moves, move{k, c})
	}
	// Last: the small GPU remainders held by WARM models.
	for len(warm) > 0 && gGPU < gpu {
		c := warm[0]
		warm = warm[1:]
		moves = append(moves, move{Stop, c})
		gGPU, gRAM = gGPU+c.m.WarmMiB, gRAM+c.m.RAMMiB
	}
	if gGPU < gpu || gRAM < ram {
		return false
	}
	for _, mv := range moves {
		if mv.c.r.InFlight > 0 {
			w.emit(Drain, mv.c.m, mv.c.r, "R3-evict", "memory needed by %s", m.Name)
		} else {
			w.emit(mv.k, mv.c.m, mv.c.r, "R3-evict", "memory needed by %s", m.Name)
		}
	}
	// Claim the memory, so that no model later in line takes it.
	w.freeGPU -= gpu
	w.freeRAM -= ram
	return true
}

// victims lists replicas that may lose their place for m, best victim first.
// WARM: lowest request rate first, then longest unused. HOT: idle before busy, then low priority,
// then low request rate, then longest unused. A busy replica is protected
// until it has been HOT for MinHot.
func (w *world) victims(m *Model) (warm, hot []candidate) {
	for _, o := range w.models {
		if o == m {
			continue
		}
		for i := range o.Replicas {
			r := &o.Replicas[i]
			switch {
			case r.State == Warm && o.Waiting == 0 && count(o, live) > o.Min:
				warm = append(warm, candidate{o, r})
			case r.State == Hot && !r.Draining && (r.InFlight == 0 || w.now.Sub(r.Since) >= w.cfg.MinHot):
				hot = append(hot, candidate{o, r})
			}
		}
	}
	sort.SliceStable(warm, func(a, b int) bool {
		x, y := warm[a], warm[b]
		if x.m.Rate != y.m.Rate {
			return x.m.Rate < y.m.Rate
		}
		return x.r.LastUsed.Before(y.r.LastUsed)
	})
	sort.SliceStable(hot, func(a, b int) bool {
		x, y := hot[a], hot[b]
		if xb, yb := x.r.InFlight > 0, y.r.InFlight > 0; xb != yb {
			return !xb
		}
		if x.m.Priority != y.m.Priority {
			return x.m.Priority < y.m.Priority
		}
		if x.m.Rate != y.m.Rate {
			return x.m.Rate < y.m.Rate
		}
		return x.r.LastUsed.Before(y.r.LastUsed)
	})
	return warm, hot
}

// R4: rolling update. Start a new replica next to the old one, then drain the old one.
// If both do not fit, drain the old one first; the router holds requests meanwhile.
func (w *world) rollOut() {
	for _, m := range w.models {
		var old *Replica
		for i := range m.Replicas {
			if r := &m.Replicas[i]; r.Outdated && serving(r) {
				old = r
				break
			}
		}
		if old == nil {
			continue
		}
		fresh := func(r *Replica) bool { return !r.Outdated && serving(r) }
		freshComing := func(r *Replica) bool { return !r.Outdated && arriving(r) }
		if count(m, fresh) == 0 {
			if count(m, freshComing) > 0 || w.starts >= w.cfg.MaxStarts {
				continue
			}
			if w.activate(m, "R4-rollout", "new revision, old replica keeps serving", true) {
				continue
			}
		}
		if old.InFlight > 0 {
			w.emit(Drain, m, old, "R4-rollout", "old revision")
		} else {
			w.emit(Stop, m, old, "R4-rollout", "old revision")
		}
	}
}

// R5: keep MinReplicas alive, and in always-on mode keep the pinned models HOT.
func (w *world) keepMinimum() {
	if w.cfg.Mode == ModeAlwaysOn {
		all := make([]Model, len(w.models))
		for i, m := range w.models {
			all[i] = *m
		}
		pinned := Pinned(w.cfg, all)
		for _, m := range w.models {
			if pinned[m.Name] && count(m, live) == 0 {
				w.activate(m, "R5-minimum", "always-on", false)
			}
		}
		return
	}
	for _, m := range w.models {
		if count(m, live) < m.Min {
			w.activate(m, "R5-minimum", "below minReplicas", false)
		}
	}
}

// R6: add a replica when every HOT replica is full. It never evicts another model.
func (w *world) scaleOut() {
	for _, m := range w.models {
		hot := count(m, serving)
		if hot == 0 || count(m, arriving) > 0 || hot >= m.Max || count(m, func(r *Replica) bool { return r.Outdated }) > 0 {
			continue
		}
		full := count(m, func(r *Replica) bool { return serving(r) && r.InFlight >= m.TargetInFlight })
		if full == hot {
			w.activate(m, "R6-scale-out", "all replicas are at their target load", false)
		}
	}
}

// R7: idle HOT replicas move down. R8: long unused WARM replicas move to COLD.
func (w *world) idle() {
	if w.cfg.Mode == ModeAlwaysOn || w.cfg.Mode == ModeSwap {
		return
	}
	for _, m := range w.models {
		if m.Waiting > 0 {
			continue
		}
		hotIdle := m.HotIdle
		if w.cfg.PopularRate > 0 && m.Rate >= w.cfg.PopularRate {
			hotIdle = time.Duration(float64(hotIdle) * w.cfg.PopularFactor)
		}
		for i := range m.Replicas {
			r := &m.Replicas[i]
			unused := w.now.Sub(r.LastUsed)
			switch {
			case serving(r) && r.InFlight == 0 && unused >= hotIdle:
				k := w.idleTarget()
				if k == Stop && count(m, live) <= m.Min {
					continue
				}
				w.emit(k, m, r, "R7-hot-idle", "idle for %s", unused.Round(time.Second))
			case r.State == Warm && unused >= m.WarmIdle && count(m, live) > m.Min:
				w.emit(Stop, m, r, "R8-warm-idle", "unused for %s", unused.Round(time.Second))
			}
		}
	}
}
