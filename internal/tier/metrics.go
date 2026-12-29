package tier

import (
	"github.com/prometheus/client_golang/prometheus"

	"kube-hibernate/internal/policy"
)

// Metrics implements Observer and exposes the live state to Prometheus.
type Metrics struct {
	transitions *prometheus.CounterVec
	wakeups     *prometheus.CounterVec
	wake        *prometheus.HistogramVec
	phase       *prometheus.GaugeVec
	state       func() []Status
	budget      func() policy.Config
}

var (
	descState    = prometheus.NewDesc("kh_model_state", "1 for the current state of each model.", []string{"model", "state"}, nil)
	descTier     = prometheus.NewDesc("kh_model_tier", "0 = COLD, 1 = WARM, 2 = HOT; transitions count as the tier they left.", []string{"model"}, nil)
	descQueue    = prometheus.NewDesc("kh_queue_length", "Requests held for a model that is not HOT.", []string{"model"}, nil)
	descInFlight = prometheus.NewDesc("kh_inflight", "Requests running on a model.", []string{"model"}, nil)
	descRate     = prometheus.NewDesc("kh_request_rate_per_minute", "Recent request rate used by the policy.", []string{"model"}, nil)
	descGPU      = prometheus.NewDesc("kh_gpu_reserved_mib", "GPU memory the operator has reserved.", []string{"model"}, nil)
	descRAM      = prometheus.NewDesc("kh_ram_reserved_mib", "CPU RAM the operator has reserved.", []string{"model"}, nil)
	descBudget   = prometheus.NewDesc("kh_budget_mib", "Configured memory budget.", []string{"kind"}, nil)
)

var allStates = []policy.State{policy.Cold, policy.Starting, policy.Hot, policy.Sleeping, policy.Warm, policy.Waking, policy.Stopping}

// NewMetrics creates and registers the operator metrics. Call Bind before the first scrape.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		transitions: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kh_transitions_total", Help: "State changes."}, []string{"model", "from", "to", "rule"}),
		wakeups:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kh_wakeups_total", Help: "Wake-ups by the tier the model came from."}, []string{"model", "tier"}),
		wake: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "kh_wake_seconds", Help: "Duration of wake-ups.",
			Buckets: []float64{.1, .2, .3, .4, .5, .75, 1, 2, 5, 10, 20, 30, 40, 50, 60, 80, 100, 150}}, []string{"model", "tier"}),
		phase: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "kh_cold_phase_seconds", Help: "Phases of the latest cold start."}, []string{"model", "phase"}),
	}
	reg.MustRegister(m)
	return m
}

// Bind connects the metrics with the manager.
func (m *Metrics) Bind(mg *Manager) {
	m.state = mg.Snapshot
	m.budget = func() policy.Config { mg.mu.Lock(); defer mg.mu.Unlock(); return mg.opts.Policy }
}

// Transition implements Observer.
func (m *Metrics) Transition(e Event) {
	if e.From != e.To {
		m.transitions.WithLabelValues(e.Model, string(e.From), string(e.To), e.Rule).Inc()
	}
}

// WakeUp implements Observer.
func (m *Metrics) WakeUp(model string, w WakeInfo) {
	m.wakeups.WithLabelValues(model, w.Tier).Inc()
	m.wake.WithLabelValues(model, w.Tier).Observe(w.WakeMs / 1000)
	for p, s := range w.Phases {
		m.phase.WithLabelValues(model, p).Set(s)
	}
}

// Describe implements prometheus.Collector.
func (m *Metrics) Describe(ch chan<- *prometheus.Desc) {
	m.transitions.Describe(ch)
	m.wakeups.Describe(ch)
	m.wake.Describe(ch)
	m.phase.Describe(ch)
	for _, d := range []*prometheus.Desc{descState, descTier, descQueue, descInFlight, descRate, descGPU, descRAM, descBudget} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (m *Metrics) Collect(ch chan<- prometheus.Metric) {
	m.transitions.Collect(ch)
	m.wakeups.Collect(ch)
	m.wake.Collect(ch)
	m.phase.Collect(ch)
	if m.state == nil {
		return
	}
	g := func(d *prometheus.Desc, v float64, l ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, l...)
	}
	for _, s := range m.state() {
		for _, st := range allStates {
			v := 0.0
			if s.State == st {
				v = 1
			}
			g(descState, v, s.ModelName, string(st))
		}
		tier := map[policy.State]float64{policy.Hot: 2, policy.Sleeping: 2, policy.Warm: 1, policy.Waking: 1}[s.State]
		g(descTier, tier, s.ModelName)
		g(descQueue, float64(s.Waiting), s.ModelName)
		g(descInFlight, float64(s.InFlight), s.ModelName)
		g(descRate, s.Rate, s.ModelName)
		g(descGPU, float64(s.GPUMiB), s.ModelName)
		g(descRAM, float64(s.RAMMiB), s.ModelName)
	}
	b := m.budget()
	g(descBudget, float64(b.GPUBudgetMiB), "gpu")
	g(descBudget, float64(b.RAMBudgetMiB), "ram")
}
