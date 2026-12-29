// Package tier keeps the live state of all models and carries out the moves
// that the policy package decides.
//
// Requests ask for a Lease. A lease is granted when the model has a HOT
// replica; until then the request waits in the model's queue. Because every
// request holds a lease, the manager always knows which replicas are busy and
// never puts one to sleep under a running request.
package tier

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"kube-hibernate/api/v1alpha1"
	"kube-hibernate/internal/policy"
)

// Reasons why Acquire refuses a request at once.
var (
	ErrUnknownModel = errors.New("unknown model")
	ErrRejected     = errors.New("model is not loaded and the policy does not allow loading it")
	ErrQueueFull    = errors.New("queue is full")
)

// Spec is what the manager needs to know about a ModelDeployment.
type Spec struct {
	Name      string // object name
	ModelName string // name used by clients
	Revision  string // hash of the pod settings
	Policy    policy.Model
	Object    *v1alpha1.ModelDeployment
}

// Ready describes a replica that finished its cold start.
type Ready struct {
	Endpoint string
	Phases   map[string]float64 // seconds per cold-start phase
}

// Executor performs the slow work. All calls block until done.
type Executor interface {
	Start(ctx context.Context, s Spec, id string) (Ready, error)
	Sleep(ctx context.Context, id, endpoint string) error
	Wake(ctx context.Context, id, endpoint string) error
	Stop(ctx context.Context, id string) error
	Healthy(ctx context.Context, endpoint string) error
}

// Event is one entry of the transition log.
type Event struct {
	Seq     int                `json:"seq"`
	Time    time.Time          `json:"time"`
	Model   string             `json:"model"`
	Replica string             `json:"replica"`
	From    policy.State       `json:"from"`
	To      policy.State       `json:"to"`
	Rule    string             `json:"rule,omitempty"`
	Reason  string             `json:"reason,omitempty"`
	Seconds float64            `json:"seconds,omitempty"` // time spent in From, for finished transitions
	Phases  map[string]float64 `json:"phases,omitempty"`
}

// WakeInfo describes the wake-up a request had to wait for.
type WakeInfo struct {
	ID      string             `json:"id"`
	Tier    string             `json:"tier"`   // WARM or COLD
	RoomMs  float64            `json:"roomMs"` // from first demand until the memory was free
	WakeMs  float64            `json:"wakeMs"` // the wake or cold start itself
	Phases  map[string]float64 `json:"phases,omitempty"`
	Replica string             `json:"replica"`
}

// Grant tells the router where to send a request.
type Grant struct {
	Endpoint string    `json:"endpoint"`
	Replica  string    `json:"replica"`
	Tier     string    `json:"tier"` // tier the model was in when the request arrived
	QueuedMs float64   `json:"queuedMs"`
	Wake     *WakeInfo `json:"wake,omitempty"`
}

// Lease marks a replica as busy until Release is called.
type Lease struct {
	Grant
	once    sync.Once
	release func()
}

// Release frees the replica. It is safe to call more than once.
func (l *Lease) Release() { l.once.Do(l.release) }

// Options are cluster-wide settings outside of the policy itself.
type Options struct {
	Policy     policy.Config
	RateWindow time.Duration
	MaxQueue   int
}

// Observer receives metrics. All methods must be fast and must not call the manager.
type Observer interface {
	Transition(e Event)
	WakeUp(model string, w WakeInfo)
}

type replica struct {
	policy.Replica
	revision string
	endpoint string
	pickedAt time.Time // when the policy decided to activate it
	wake     *WakeInfo
	suspect  bool
}

type waiter struct {
	arrived time.Time
	tier    string
	exclude string
	ch      chan *Lease // receives exactly one lease, or is closed when the model is removed
}

type model struct {
	spec       Spec
	replicas   []*replica
	waiters    []*waiter
	arrivals   []time.Time
	demandFrom time.Time
	lastReason string
	failures   int
	retryAt    time.Time
	removed    bool
}

// Manager owns all models. Create it with New and start it with Run.
type Manager struct {
	exec     Executor
	obs      Observer
	now      func() time.Time
	onChange func(name string)
	kick     chan struct{}
	gpu      sync.Mutex // one sleep or wake at a time, see docs/DESIGN.md

	mu     sync.Mutex
	opts   Options
	models map[string]*model // by object name
	events []Event
	ctx    context.Context
	wg     sync.WaitGroup
}

// New returns a manager. onChange is called, without locks held, when a model's status changed.
func New(exec Executor, opts Options, obs Observer, onChange func(string)) *Manager {
	if onChange == nil {
		onChange = func(string) {}
	}
	return &Manager{exec: exec, obs: obs, opts: opts, now: time.Now, onChange: onChange,
		kick: make(chan struct{}, 1), models: map[string]*model{}, ctx: context.Background()}
}

// Run evaluates the policy on every change and at least every 250 ms until ctx ends.
func (m *Manager) Run(ctx context.Context) error {
	m.mu.Lock()
	m.ctx = ctx
	m.mu.Unlock()
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			m.wg.Wait()
			return nil
		case <-t.C:
		case <-m.kick:
		}
		m.step()
	}
}

func (m *Manager) poke() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// SetOptions replaces the settings while running.
func (m *Manager) SetOptions(o Options) {
	m.mu.Lock()
	m.opts = o
	m.mu.Unlock()
	m.poke()
}

// Upsert adds or updates a model.
func (m *Manager) Upsert(s Spec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	md := m.models[s.Name]
	if md == nil {
		md = &model{}
		m.models[s.Name] = md
	}
	md.spec, md.removed = s, false
	for _, r := range md.replicas {
		r.Outdated = r.revision != s.Revision
	}
	m.poke()
}

// Remove stops all replicas of a model and fails its held requests.
func (m *Manager) Remove(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	md := m.models[name]
	if md == nil || md.removed {
		return
	}
	md.removed = true
	for _, w := range md.waiters {
		close(w.ch)
	}
	md.waiters = nil
	for _, r := range md.replicas {
		if r.State != policy.Stopping {
			m.beginStop(md, r, "removed", "ModelDeployment was deleted")
		}
	}
	if len(md.replicas) == 0 {
		delete(m.models, name)
	}
}

// Adopt registers a running pod that this manager did not start,
// which happens after an operator restart.
func (m *Manager) Adopt(name, id, revision, endpoint string, state policy.State) {
	m.mu.Lock()
	defer m.mu.Unlock()
	md := m.models[name]
	if md == nil || m.find(md, id) != nil {
		return
	}
	now := m.now()
	md.replicas = append(md.replicas, &replica{endpoint: endpoint, revision: revision, Replica: policy.Replica{
		ID: id, State: state, Since: now, LastUsed: now, Outdated: revision != md.spec.Revision}})
	m.log(md, id, policy.Cold, state, "adopt", "found running pod", 0, nil)
	m.poke()
}

// Knows reports if the manager already tracks the replica.
func (m *Manager) Knows(name, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	md := m.models[name]
	return md != nil && m.find(md, id) != nil
}

// Lost tells the manager that a pod died or is being deleted by someone else.
func (m *Manager) Lost(name, id, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	md := m.models[name]
	if md == nil {
		return
	}
	r := m.find(md, id)
	if r == nil || r.State == policy.Stopping {
		return
	}
	// Go through Stopping, so its memory stays reserved until the pod is really gone.
	m.beginStop(md, r, "lost", reason)
	m.poke()
}

// Acquire waits until modelName has a HOT replica and returns a lease on it.
// exclude names a replica that just failed this request; it is health checked
// and not handed out to this request again.
func (m *Manager) Acquire(ctx context.Context, modelName, exclude string) (*Lease, error) {
	m.mu.Lock()
	md := m.byModelName(modelName)
	if md == nil {
		m.mu.Unlock()
		return nil, ErrUnknownModel
	}
	now := m.now()
	if exclude != "" {
		if r := m.find(md, exclude); r != nil && !r.suspect && r.State == policy.Hot {
			r.suspect = true
			m.wg.Go(func() { m.check(md, r) })
		}
	} else {
		md.arrivals = append(md.arrivals, now)
	}
	if m.opts.Policy.Mode == policy.ModeAlwaysOn && !policy.Pinned(m.opts.Policy, m.views(now))[md.spec.Name] {
		m.mu.Unlock()
		return nil, ErrRejected
	}
	if m.opts.MaxQueue > 0 && len(md.waiters) >= m.opts.MaxQueue {
		m.mu.Unlock()
		return nil, ErrQueueFull
	}
	w := &waiter{arrived: now, tier: currentTier(md), exclude: exclude, ch: make(chan *Lease, 1)}
	if len(md.waiters) == 0 {
		md.demandFrom = now
	}
	md.waiters = append(md.waiters, w)
	m.grant(md)
	m.mu.Unlock()
	m.poke()

	select {
	case l, ok := <-w.ch:
		if !ok {
			return nil, ErrUnknownModel
		}
		return l, nil
	case <-ctx.Done():
	}
	m.mu.Lock()
	for i, x := range md.waiters {
		if x == w {
			md.waiters = append(md.waiters[:i], md.waiters[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	select { // the lease may have been granted at the same moment
	case l, ok := <-w.ch:
		if ok {
			l.Release()
		}
	default:
	}
	return nil, ctx.Err()
}

func currentTier(md *model) string {
	tier := "COLD"
	for _, r := range md.replicas {
		switch r.State {
		case policy.Hot:
			if !r.Draining && !r.suspect {
				return "HOT"
			}
			tier = "WARM"
		case policy.Warm, policy.Waking, policy.Sleeping:
			tier = "WARM"
		}
	}
	return tier
}

// grant hands HOT replicas to waiting requests, in arrival order. Caller holds mu.
func (m *Manager) grant(md *model) {
	rest := md.waiters[:0]
	for _, w := range md.waiters {
		r := pick(md, w.exclude)
		if r == nil {
			rest = append(rest, w)
			continue
		}
		now := m.now()
		r.InFlight++
		r.LastUsed = now
		l := &Lease{Grant: Grant{Endpoint: r.endpoint, Replica: r.ID, Tier: w.tier,
			QueuedMs: ms(now.Sub(w.arrived))}}
		if w.tier != "HOT" {
			l.Wake = r.wake
		}
		l.release = func() {
			m.mu.Lock()
			r.InFlight--
			r.LastUsed = m.now()
			m.mu.Unlock()
			m.poke()
		}
		w.ch <- l
	}
	clear(md.waiters[len(rest):])
	md.waiters = rest
}

// pick fills the first replica up to its target before using the next one, so
// that extra replicas become idle and can sleep. If all are full it takes the least busy.
func pick(md *model, exclude string) *replica {
	var best *replica
	for _, r := range md.replicas {
		if r.State != policy.Hot || r.Draining || r.suspect || r.ID == exclude {
			continue
		}
		if r.InFlight < md.spec.Policy.TargetInFlight && !r.Outdated {
			return r
		}
		if best == nil || best.Outdated && !r.Outdated || best.Outdated == r.Outdated && r.InFlight < best.InFlight {
			best = r
		}
	}
	return best
}

func (m *Manager) check(md *model, r *replica) {
	ctx, cancel := context.WithTimeout(m.ctx, 2*time.Second)
	defer cancel()
	err := m.exec.Healthy(ctx, r.endpoint)
	m.mu.Lock()
	defer m.mu.Unlock()
	r.suspect = false
	if err != nil && r.State == policy.Hot {
		m.beginStop(md, r, "lost", "health check failed: "+err.Error())
	}
	m.poke()
}

func (m *Manager) byModelName(n string) *model {
	for _, md := range m.models {
		if md.spec.ModelName == n && !md.removed {
			return md
		}
	}
	return nil
}

func (m *Manager) find(md *model, id string) *replica {
	for _, r := range md.replicas {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func (m *Manager) drop(md *model, r *replica) {
	for i, x := range md.replicas {
		if x == r {
			md.replicas = append(md.replicas[:i:i], md.replicas[i+1:]...)
			break
		}
	}
	if md.removed && len(md.replicas) == 0 && m.models[md.spec.Name] == md {
		delete(m.models, md.spec.Name)
	}
}

// views builds the policy input. Caller holds mu.
func (m *Manager) views(now time.Time) []policy.Model {
	out := make([]policy.Model, 0, len(m.models))
	for _, md := range m.models {
		v := md.spec.Policy
		v.Name = md.spec.Name
		cut := now.Add(-m.opts.RateWindow)
		for len(md.arrivals) > 0 && md.arrivals[0].Before(cut) {
			md.arrivals = md.arrivals[1:]
		}
		if m.opts.RateWindow > 0 {
			v.Rate = float64(len(md.arrivals)) / m.opts.RateWindow.Minutes()
		}
		if !md.removed && !now.Before(md.retryAt) {
			v.Waiting = len(md.waiters)
			if v.Waiting > 0 {
				v.OldestWait = md.waiters[0].arrived
			}
		}
		if md.removed || now.Before(md.retryAt) {
			v.Min = 0
		}
		v.Replicas = nil
		for _, r := range md.replicas {
			v.Replicas = append(v.Replicas, r.Replica)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// step runs the policy once and starts the resulting moves.
func (m *Manager) step() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, md := range m.models {
		m.grant(md)
	}
	now := m.now()
	for _, a := range policy.Decide(m.opts.Policy, m.views(now), now) {
		md := m.models[a.Model]
		if md == nil {
			continue
		}
		r := m.find(md, a.Replica)
		if a.Kind != policy.Start && r == nil {
			continue
		}
		switch a.Kind {
		case policy.Start:
			r = &replica{revision: md.spec.Revision, pickedAt: now, Replica: policy.Replica{
				ID: fmt.Sprintf("%s-%06x", md.spec.Name, rand.IntN(1<<24)), State: policy.Starting, Since: now, LastUsed: now}}
			md.replicas = append(md.replicas, r)
			m.log(md, r.ID, policy.Cold, policy.Starting, a.Rule, a.Reason, 0, nil)
			spec := md.spec
			m.wg.Go(func() { m.start(md, r, spec) })
		case policy.Wake:
			r.pickedAt = now
			m.move(md, r, policy.Waking, a.Rule, a.Reason, nil)
			m.wg.Go(func() { m.wake(md, r) })
		case policy.Sleep:
			m.move(md, r, policy.Sleeping, a.Rule, a.Reason, nil)
			m.wg.Go(func() { m.sleep(md, r) })
		case policy.Stop:
			m.beginStop(md, r, a.Rule, a.Reason)
		case policy.Drain:
			r.Draining = true
			m.log(md, r.ID, policy.Hot, policy.Hot, a.Rule, "drain: "+a.Reason, 0, nil)
		}
	}
}

func (m *Manager) start(md *model, r *replica, s Spec) {
	ready, err := m.exec.Start(m.ctx, s, r.ID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.State != policy.Starting { // lost or removed meanwhile
		return
	}
	if err != nil {
		md.failures++
		md.retryAt = m.now().Add(min(time.Minute, time.Second<<min(md.failures, 6)))
		m.beginStop(md, r, "start-failed", err.Error())
		return
	}
	md.failures = 0
	r.endpoint = ready.Endpoint
	m.arrived(md, r, "COLD", ready.Phases)
}

func (m *Manager) wake(md *model, r *replica) {
	m.gpu.Lock()
	err := m.exec.Wake(m.ctx, r.ID, r.endpoint)
	m.gpu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.State != policy.Waking {
		return
	}
	if err != nil {
		m.beginStop(md, r, "wake-failed", err.Error())
		return
	}
	m.arrived(md, r, "WARM", nil)
}

// arrived finishes a wake-up: the replica is HOT and serves the queue. Caller holds mu.
func (m *Manager) arrived(md *model, r *replica, tier string, phases map[string]float64) {
	now := m.now()
	w := &WakeInfo{ID: fmt.Sprintf("%s@%d", r.ID, now.UnixMilli()), Tier: tier, Replica: r.ID,
		WakeMs: ms(now.Sub(r.pickedAt)), Phases: phases}
	if len(md.waiters) > 0 && r.pickedAt.After(md.demandFrom) {
		w.RoomMs = ms(r.pickedAt.Sub(md.demandFrom))
	}
	r.wake, r.LastUsed = w, now
	m.move(md, r, policy.Hot, "", "", phases)
	if m.obs != nil {
		m.obs.WakeUp(md.spec.ModelName, *w)
	}
	m.grant(md)
	m.poke()
}

func (m *Manager) sleep(md *model, r *replica) {
	m.gpu.Lock()
	err := m.exec.Sleep(m.ctx, r.ID, r.endpoint)
	m.gpu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.State != policy.Sleeping {
		return
	}
	if err != nil {
		m.beginStop(md, r, "sleep-failed", err.Error())
		return
	}
	r.Draining = false
	m.move(md, r, policy.Warm, "", "", nil)
	m.poke()
}

// beginStop marks a replica as Stopping and deletes its pod. Caller holds mu.
func (m *Manager) beginStop(md *model, r *replica, rule, reason string) {
	r.FromWarm = r.State == policy.Warm
	m.move(md, r, policy.Stopping, rule, reason, nil)
	m.wg.Go(func() {
		for m.ctx.Err() == nil {
			if err := m.exec.Stop(m.ctx, r.ID); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.move(md, r, policy.Cold, "", "", nil)
		m.drop(md, r)
		m.poke()
	})
}

// move changes the state and logs it. Caller holds mu.
func (m *Manager) move(md *model, r *replica, to policy.State, rule, reason string, phases map[string]float64) {
	now := m.now()
	from, spent := r.State, now.Sub(r.Since)
	r.State, r.Since = to, now
	m.log(md, r.ID, from, to, rule, reason, spent.Seconds(), phases)
}

func (m *Manager) log(md *model, id string, from, to policy.State, rule, reason string, sec float64, phases map[string]float64) {
	e := Event{Seq: len(m.events) + 1, Time: m.now(), Model: md.spec.ModelName, Replica: id, From: from, To: to,
		Rule: rule, Reason: reason, Seconds: sec, Phases: phases}
	m.events = append(m.events, e)
	if rule != "" {
		md.lastReason = rule + ": " + reason
	}
	if m.obs != nil {
		m.obs.Transition(e)
	}
	go m.onChange(md.spec.Name)
}

// Events returns the log entries after seq.
func (m *Manager) Events(after int) []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	if after < 0 || after >= len(m.events) {
		return []Event{}
	}
	return append([]Event{}, m.events[after:]...)
}

// Status is a snapshot of one model.
type Status struct {
	Name       string           `json:"name"`
	ModelName  string           `json:"model"`
	State      policy.State     `json:"state"`
	Hot        int              `json:"hot"`
	Warm       int              `json:"warm"`
	Updated    int              `json:"updated"`
	Waiting    int              `json:"waiting"`
	InFlight   int              `json:"inFlight"`
	GPUMiB     int              `json:"gpuMiB"`
	RAMMiB     int              `json:"ramMiB"`
	Rate       float64          `json:"rate"`
	LastReason string           `json:"lastReason"`
	Replicas   []policy.Replica `json:"replicas"`
}

// better orders states for the summary: the most useful replica wins.
var better = map[policy.State]int{policy.Cold: 0, policy.Stopping: 1, policy.Starting: 2,
	policy.Sleeping: 3, policy.Warm: 4, policy.Waking: 5, policy.Hot: 6}

// Snapshot returns the status of all models, sorted by name.
func (m *Manager) Snapshot() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Status
	for _, v := range m.views(m.now()) {
		md := m.models[v.Name]
		s := Status{Name: v.Name, ModelName: md.spec.ModelName, State: policy.Cold, Waiting: len(md.waiters),
			Rate: v.Rate, LastReason: md.lastReason, Replicas: v.Replicas}
		for i := range v.Replicas {
			r := &v.Replicas[i]
			if better[r.State] > better[s.State] {
				s.State = r.State
			}
			switch r.State {
			case policy.Hot:
				s.Hot++
			case policy.Warm:
				s.Warm++
			}
			if !r.Outdated {
				s.Updated++
			}
			s.InFlight += r.InFlight
			s.GPUMiB += policy.GPUMiB(&v, r)
			s.RAMMiB += v.RAMMiB
		}
		out = append(out, s)
	}
	return out
}

// Models lists the client-facing model names.
func (m *Manager) Models() []string {
	var out []string
	for _, s := range m.Snapshot() {
		out = append(out, s.ModelName)
	}
	return out
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
