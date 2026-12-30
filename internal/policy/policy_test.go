package policy

import (
	"strconv"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return t0.Add(-d) }

func cfg(mode Mode) Config {
	return Config{Mode: mode, GPUBudgetMiB: 4000, RAMBudgetMiB: 10000, MinHot: 5 * time.Second, MaxStarts: 1}
}

func model(name string, rs ...Replica) Model {
	return Model{Name: name, HotMiB: 1500, WarmMiB: 300, RAMMiB: 2500, Max: 1, TargetInFlight: 4,
		HotIdle: 30 * time.Second, WarmIdle: 5 * time.Minute, Replicas: rs}
}

func rep(id string, s State, unused time.Duration) Replica {
	return Replica{ID: id, State: s, Since: ago(time.Minute), LastUsed: ago(unused)}
}

func waiting(m Model, d time.Duration) Model { m.Waiting, m.OldestWait = 1, ago(d); return m }

// want checks the moves as "Kind model/replica" strings, in order.
func want(t *testing.T, got []Action, exp ...string) {
	t.Helper()
	var s []string
	for _, a := range got {
		if a.Rule == "" || a.Reason == "" {
			t.Errorf("action without rule or reason: %+v", a)
		}
		s = append(s, string(a.Kind)+" "+a.Model+"/"+a.Replica)
	}
	if len(s) != len(exp) {
		t.Fatalf("got %q, want %q", s, exp)
	}
	for i := range s {
		if s[i] != exp[i] {
			t.Fatalf("got %q, want %q", s, exp)
		}
	}
}

func TestDecide(t *testing.T) {
	busy := rep("b", Hot, 0)
	busy.InFlight = 2
	freshBusy := busy
	freshBusy.Since = ago(time.Second)
	drained := rep("b", Hot, 0)
	drained.Draining = true
	drainingBusy := busy
	drainingBusy.Draining = true
	oldWarm := rep("a", Warm, time.Second)
	oldWarm.Outdated = true
	oldHot := rep("a", Hot, time.Second)
	oldHot.Outdated = true
	oldBusy := busy
	oldBusy.ID, oldBusy.Outdated = "a", true
	low := model("b", rep("b", Hot, time.Second))
	low.Priority = -1
	popular := model("a", rep("a", Hot, 40*time.Second))
	popular.Rate = 20
	pinnedWarm := model("a", rep("a", Warm, time.Hour))
	pinnedWarm.Min = 1
	wide := model("a", busy)
	wide.Max, wide.TargetInFlight = 2, 2
	ramCfg := cfg(ModeTiered)
	ramCfg.RAMBudgetMiB = 5000
	popCfg := cfg(ModeTiered)
	popCfg.PopularRate, popCfg.PopularFactor = 10, 2

	tests := []struct {
		name string
		cfg  Config
		in   []Model
		want []string
	}{
		{"nothing to do", cfg(ModeTiered), []Model{model("a")}, nil},
		{"demand starts a cold model", cfg(ModeTiered), []Model{waiting(model("a"), 0)}, []string{"Start a/"}},
		{"demand wakes a warm model", cfg(ModeTiered), []Model{waiting(model("a", rep("a", Warm, 0)), 0)}, []string{"Wake a/a"}},
		{"no second activation while one is coming", cfg(ModeTiered), []Model{waiting(model("a", rep("a", Waking, 0)), 0)}, nil},
		{"a full GPU puts the longest unused model to sleep", cfg(ModeTiered), []Model{
			model("a", rep("a", Hot, 9*time.Second)), model("b", rep("b", Hot, 3*time.Second)),
			waiting(model("c", rep("c", Warm, 0)), 0)}, []string{"Sleep a/a"}},
		{"low priority is evicted before longest unused", cfg(ModeTiered), []Model{
			model("a", rep("a", Hot, 9*time.Second)), low, waiting(model("c", rep("c", Warm, 0)), 0)}, []string{"Sleep b/b"}},
		{"a busy victim is drained", cfg(ModeTiered), []Model{
			model("a", busy), model("b", busy), waiting(model("c", rep("c", Warm, 0)), 0)}, []string{"Drain a/b"}},
		{"a busy victim is protected by MinHot", cfg(ModeTiered), []Model{
			model("a", freshBusy), model("b", freshBusy), waiting(model("c", rep("c", Warm, 0)), 0)}, nil},
		{"a drain in progress is not repeated", cfg(ModeTiered), []Model{
			model("a", busy), model("b", drainingBusy), waiting(model("c", rep("c", Warm, 0)), 0)}, nil},
		{"a drained replica sleeps", cfg(ModeTiered), []Model{model("b", drained)}, []string{"Sleep b/b"}},
		{"a drained replica stops without the warm tier", cfg(ModeSwap), []Model{model("b", drained)}, []string{"Stop b/b"}},
		{"RAM pressure stops the longest unused warm model if rates are equal", ramCfg, []Model{
			model("a", rep("a", Warm, 9*time.Second)), model("b", rep("b", Warm, 3*time.Second)), waiting(model("c"), 0)},
			[]string{"Stop a/a"}},
		{"RAM pressure turns a hot victim cold when nothing is warm", ramCfg, []Model{
			model("a", rep("a", Hot, 9*time.Second)), model("b", rep("b", Hot, 3*time.Second)), waiting(model("c"), 0)},
			[]string{"Stop a/a"}},
		{"only one cold start at a time, oldest first", cfg(ModeTiered), []Model{
			waiting(model("a"), time.Second), waiting(model("b"), 2*time.Second)}, []string{"Start b/"}},
		{"no early eviction for a model that can not start yet", cfg(ModeSwap), []Model{
			model("a", rep("a", Hot, 9*time.Second)), model("b", rep("b", Hot, 3*time.Second)),
			waiting(model("c"), 2*time.Second), waiting(model("d"), time.Second)}, []string{"Stop a/a"}},
		{"the start slot stays reserved while room is being made", cfg(ModeSwap), []Model{
			model("a", rep("a", Stopping, 0)), model("b", rep("b", Hot, 3*time.Second)),
			waiting(model("c"), 2*time.Second), waiting(model("d"), time.Second)}, nil},
		{"a warm model may still make room while a cold start is pending", cfg(ModeTiered), []Model{
			model("a", rep("a", Hot, 9*time.Second)), model("b", rep("b", Hot, 3*time.Second)),
			waiting(model("c"), 2*time.Second), waiting(model("d", rep("d", Warm, 0)), time.Second)}, []string{"Sleep a/a", "Sleep b/b"}},
		{"demand for a draining model does not start a second copy", cfg(ModeTiered), []Model{waiting(model("b", drainingBusy), 0)}, nil},
		{"idle hot goes warm", cfg(ModeTiered), []Model{model("a", rep("a", Hot, 31*time.Second))}, []string{"Sleep a/a"}},
		{"idle hot goes cold in scale-to-zero", cfg(ModeScaleToZero), []Model{model("a", rep("a", Hot, 31*time.Second))}, []string{"Stop a/a"}},
		{"idle hot stays in swap", cfg(ModeSwap), []Model{model("a", rep("a", Hot, time.Hour))}, nil},
		{"popular model stays hot longer", popCfg, []Model{popular}, nil},
		{"unused warm goes cold", cfg(ModeTiered), []Model{model("a", rep("a", Warm, 6*time.Minute))}, []string{"Stop a/a"}},
		{"minReplicas keeps warm", cfg(ModeTiered), []Model{pinnedWarm}, nil},
		{"scale out when full and memory is free", cfg(ModeTiered), []Model{wide}, []string{"Start a/"}},
		{"scale out never evicts", cfg(ModeTiered), []Model{wide, model("c", rep("c", Hot, 9*time.Second))}, nil},
		{"always-on starts what fits, one at a time", cfg(ModeAlwaysOn), []Model{model("a"), model("b"), waiting(model("c"), 0)}, []string{"Start a/"}},
		{"always-on ignores demand for the rest", cfg(ModeAlwaysOn), []Model{
			model("a", rep("a", Hot, time.Hour)), model("b", rep("b", Hot, time.Hour)), waiting(model("c"), 0)}, nil},
		{"outdated warm replica is stopped", cfg(ModeTiered), []Model{model("a", oldWarm)}, []string{"Stop a/a"}},
		{"rollout starts the new replica first", cfg(ModeTiered), []Model{model("a", oldHot)}, []string{"Start a/"}},
		{"rollout waits for the new replica", cfg(ModeTiered), []Model{model("a", oldHot, rep("n", Starting, 0))}, nil},
		{"rollout drains a busy old replica", cfg(ModeTiered), []Model{model("a", oldBusy, rep("n", Hot, 0))}, []string{"Drain a/a"}},
		{"rollout stops an idle old replica", cfg(ModeTiered), []Model{model("a", oldHot, rep("n", Hot, 0))}, []string{"Stop a/a"}},
		{"rollout evicts an idle neighbour", cfg(ModeTiered), []Model{model("a", oldHot), model("c", rep("c", Hot, 9*time.Second))}, []string{"Sleep c/c"}},
		{"rollout without room replaces in place", cfg(ModeTiered), []Model{model("a", oldBusy), model("c", freshBusy)}, []string{"Drain a/a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { want(t, Decide(tc.cfg, tc.in, t0), tc.want...) })
	}
}

func TestClaimedMemoryIsNotStolen(t *testing.T) {
	// c waits longest and needs 1500; only 1000 is free now, the rest is on its way.
	small := waiting(model("d", rep("d", Warm, 0)), 0)
	small.HotMiB = 800
	in := []Model{model("a", rep("a", Hot, 0)), model("b", rep("b", Stopping, 0)), waiting(model("c"), time.Minute), small}
	c := cfg(ModeTiered)
	c.GPUBudgetMiB = 4300
	for _, a := range Decide(c, in, t0) {
		if a.Model == "d" && a.Kind == Wake {
			t.Fatalf("d took memory claimed by c: %+v", a)
		}
	}
}

func TestPinned(t *testing.T) {
	hi := model("z")
	hi.Priority = 10
	p := Pinned(cfg(ModeAlwaysOn), []Model{model("a"), model("b"), hi})
	if !p["z"] || !p["a"] || p["b"] || len(p) != 2 {
		t.Fatalf("pinned = %v", p)
	}
}

// The budget must hold in every reachable state, whatever the demand.
func TestBudgetIsNeverExceeded(t *testing.T) {
	c := cfg(ModeTiered)
	seed := uint32(7)
	rnd := func(n int) int { seed = seed*1664525 + 1013904223; return int(seed>>8) % n }
	models := []Model{model("a"), model("b"), model("c"), model("d")}
	now, ids := t0, 0
	for step := range 20000 {
		now = now.Add(time.Duration(rnd(3000)) * time.Millisecond)
		for i := range models {
			m := &models[i]
			if rnd(6) == 0 && m.Waiting == 0 {
				m.Waiting, m.OldestWait = 1, now
			}
			keep := m.Replicas[:0]
			for _, r := range m.Replicas {
				if rnd(2) == 0 { // finish transitions
					switch r.State {
					case Starting, Waking:
						r.State, r.Since = Hot, now
					case Sleeping:
						r.State, r.Since, r.Draining = Warm, now, false
					case Stopping:
						continue
					}
				}
				if r.State == Hot && !r.Draining && m.Waiting > 0 {
					m.Waiting, r.InFlight, r.LastUsed = 0, 1, now
				} else if rnd(3) == 0 {
					r.InFlight = 0
				}
				keep = append(keep, r)
			}
			m.Replicas = keep
		}
		for _, a := range Decide(c, models, now) {
			for i := range models {
				m := &models[i]
				if m.Name != a.Model {
					continue
				}
				if a.Kind == Start {
					ids++
					m.Replicas = append(m.Replicas, Replica{ID: strconv.Itoa(ids), State: Starting, Since: now, LastUsed: now})
					continue
				}
				for j := range m.Replicas {
					if r := &m.Replicas[j]; r.ID == a.Replica && r.State != Stopping {
						switch a.Kind {
						case Wake:
							r.State = Waking
						case Drain:
							r.Draining = true
						case Sleep, Stop:
							if r.InFlight > 0 {
								t.Fatalf("step %d: %s of a busy replica", step, a.Kind)
							}
							r.FromWarm = r.State == Warm
							r.State = map[Kind]State{Sleep: Sleeping, Stop: Stopping}[a.Kind]
						}
					}
				}
			}
		}
		gpu, ram := 0, 0
		for i := range models {
			for j := range models[i].Replicas {
				gpu += GPUMiB(&models[i], &models[i].Replicas[j])
				ram += models[i].RAMMiB
			}
		}
		if gpu > c.GPUBudgetMiB || ram > c.RAMBudgetMiB {
			t.Fatalf("step %d: budget exceeded: gpu=%d ram=%d", step, gpu, ram)
		}
	}
}

// If CPU RAM is short, the WARM model with the lowest request rate is stopped first.
func TestWarmVictimOrder(t *testing.T) {
	warm := func(name string, rate float64, unused time.Duration) Model {
		m := model(name, rep(name, Warm, unused))
		m.Rate = rate
		return m
	}
	with := func(m Model, f func(*Model)) Model { f(&m); return m }
	cold := waiting(model("z"), 0) // needs 2500 MiB of RAM

	for _, tc := range []struct {
		name   string
		ram    int
		models []Model
		exp    []string
	}{
		{"least popular goes first, although it was used last", 5000,
			[]Model{warm("a", 20, 30*time.Second), warm("b", 1, time.Second), cold}, []string{"Stop b/b"}},
		{"the order of the names does not matter", 5000,
			[]Model{warm("a", 1, time.Second), warm("b", 20, 30*time.Second), cold}, []string{"Stop a/a"}},
		{"same rate: longest unused goes first", 5000,
			[]Model{warm("a", 5, 3*time.Second), warm("b", 5, 9*time.Second), cold}, []string{"Stop b/b"}},
		{"no recent requests at all: longest unused goes first", 5000,
			[]Model{warm("a", 0, 70*time.Second), warm("b", 0, 90*time.Second), cold}, []string{"Stop b/b"}},
		{"three models: only the least popular one is stopped", 7500,
			[]Model{warm("a", 12, 50*time.Second), warm("b", 3, time.Second), warm("c", 7, 40*time.Second), cold}, []string{"Stop b/b"}},
		{"two must go: lowest rates first", 5000,
			[]Model{warm("a", 12, 50*time.Second), warm("b", 3, time.Second), warm("c", 7, 40*time.Second), cold}, []string{"Stop b/b", "Stop c/c"}},
		{"a model with held requests is not a victim, even if it is the least popular", 5000,
			[]Model{warm("a", 20, 30*time.Second), with(warm("b", 1, time.Second), func(m *Model) { m.Waiting, m.OldestWait = 1, t0 }),
				waiting(model("z"), time.Second)}, []string{"Stop a/a", "Wake b/b"}},
		{"minReplicas protects the least popular model", 5000,
			[]Model{warm("a", 20, 30*time.Second), with(warm("b", 1, time.Second), func(m *Model) { m.Min = 1 }), cold}, []string{"Stop a/a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg(ModeTiered)
			c.RAMBudgetMiB = tc.ram
			want(t, Decide(c, tc.models, t0), tc.exp...)
		})
	}
}
