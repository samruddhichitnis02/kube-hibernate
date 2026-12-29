package tier

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"kube-hibernate/internal/policy"
)

// fakeExec simulates pods with short delays and checks that no busy replica is touched.
type fakeExec struct {
	mu        sync.Mutex
	starts    int
	wakes     int
	sleeps    int
	stops     int
	startErr  error
	unhealthy map[string]bool
	transit   int
	maxGPU    int // most sleeps and wakes seen at the same time
	hold      chan struct{}
}

func (f *fakeExec) Start(ctx context.Context, _ Spec, id string) (Ready, error) {
	f.mu.Lock()
	f.starts++
	err, hold := f.startErr, f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return Ready{}, ctx.Err()
		}
	}
	time.Sleep(20 * time.Millisecond)
	return Ready{Endpoint: "http://" + id, Phases: map[string]float64{"weight_loading": 0.02}}, err
}

func (f *fakeExec) gpu(n *int) {
	f.mu.Lock()
	*n++
	f.transit++
	f.maxGPU = max(f.maxGPU, f.transit)
	f.mu.Unlock()
	time.Sleep(3 * time.Millisecond)
	f.mu.Lock()
	f.transit--
	f.mu.Unlock()
}
func (f *fakeExec) Sleep(context.Context, string, string) error { f.gpu(&f.sleeps); return nil }
func (f *fakeExec) Wake(context.Context, string, string) error  { f.gpu(&f.wakes); return nil }
func (f *fakeExec) Stop(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	return nil
}
func (f *fakeExec) Healthy(_ context.Context, ep string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unhealthy[ep] {
		return errors.New("down")
	}
	return nil
}
func (f *fakeExec) get(n *int) int { f.mu.Lock(); defer f.mu.Unlock(); return *n }

func setup(t *testing.T, mode policy.Mode, names ...string) (*Manager, *fakeExec) {
	t.Helper()
	f := &fakeExec{unhealthy: map[string]bool{}}
	m := New(f, Options{RateWindow: time.Minute, MaxQueue: 100, Policy: policy.Config{
		Mode: mode, GPUBudgetMiB: 1000, RAMBudgetMiB: 10000, MinHot: 0, MaxStarts: 1}}, nil, nil)
	for _, n := range names {
		m.Upsert(testSpec(n, "v1"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = m.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return m, f
}

// Each model needs 800 of the 1000 MiB, so exactly one can be HOT.
func testSpec(name, rev string) Spec {
	return Spec{Name: name, ModelName: name, Revision: rev, Policy: policy.Model{
		HotMiB: 800, WarmMiB: 50, RAMMiB: 1000, Max: 1, TargetInFlight: 4, HotIdle: time.Hour, WarmIdle: time.Hour}}
}

func acquire(t *testing.T, m *Manager, model, exclude string) *Lease {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	l, err := m.Acquire(ctx, model, exclude)
	if err != nil {
		t.Fatalf("acquire %s: %v", model, err)
	}
	return l
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 300 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func state(m *Manager, name string) policy.State {
	for _, s := range m.Snapshot() {
		if s.Name == name {
			return s.State
		}
	}
	return ""
}

func TestColdThenHotThenWarm(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a", "b")
	l := acquire(t, m, "a", "")
	if l.Tier != "COLD" || l.Wake == nil || l.Wake.Phases["weight_loading"] == 0 {
		t.Fatalf("first request: %+v", l.Grant)
	}
	l.Release()
	l = acquire(t, m, "a", "")
	if l.Tier != "HOT" || l.Wake != nil {
		t.Fatalf("second request: %+v", l.Grant)
	}
	l.Release()
	acquire(t, m, "b", "").Release() // needs the memory of a, so a must sleep
	if s := state(m, "a"); s != policy.Warm {
		t.Fatalf("a is %s, want Warm", s)
	}
	l = acquire(t, m, "a", "")
	defer l.Release()
	if l.Tier != "WARM" || f.get(&f.starts) != 2 {
		t.Fatalf("a should wake without a new pod: %+v starts=%d", l.Grant, f.starts)
	}
}

func TestBusyReplicaIsNotEvicted(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a", "b")
	l := acquire(t, m, "a", "")
	got := make(chan *Lease, 1)
	go func() { x, _ := m.Acquire(context.Background(), "b", ""); got <- x }()
	time.Sleep(100 * time.Millisecond)
	if f.get(&f.sleeps) != 0 {
		t.Fatal("a was put to sleep under a running request")
	}
	l.Release()
	l.Release() // a second release must be harmless
	select {
	case x := <-got:
		x.Release()
	case <-time.After(3 * time.Second):
		t.Fatal("b never became HOT")
	}
}

func TestCancelledWaiterLeavesNoLease(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a")
	f.mu.Lock()
	f.hold = make(chan struct{})
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.Acquire(ctx, "a", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	close(f.hold)
	eventually(t, "a is hot and free", func() bool { s := m.Snapshot()[0]; return s.State == policy.Hot && s.InFlight == 0 && s.Waiting == 0 })
}

func TestErrors(t *testing.T) {
	m, _ := setup(t, policy.ModeAlwaysOn, "a", "b")
	if _, err := m.Acquire(t.Context(), "nope", ""); !errors.Is(err, ErrUnknownModel) {
		t.Fatalf("unknown model: %v", err)
	}
	if _, err := m.Acquire(t.Context(), "b", ""); !errors.Is(err, ErrRejected) {
		t.Fatalf("model that does not fit: %v", err)
	}
	acquire(t, m, "a", "").Release()
}

func TestLostPodIsReplaced(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a")
	l := acquire(t, m, "a", "")
	m.Lost("a", l.Replica, "killed")
	l2 := acquire(t, m, "a", l.Replica)
	defer l2.Release()
	l.Release()
	if l2.Replica == l.Replica || f.get(&f.starts) != 2 {
		t.Fatalf("want a new replica, got %s again", l2.Replica)
	}
}

func TestFailedReplicaIsCheckedAndReplaced(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a")
	l := acquire(t, m, "a", "")
	f.mu.Lock()
	f.unhealthy[l.Endpoint] = true
	f.mu.Unlock()
	l.Release()
	l2 := acquire(t, m, "a", l.Replica)
	defer l2.Release()
	if l2.Replica == l.Replica {
		t.Fatal("got the broken replica again")
	}
}

func TestStartFailureBacksOff(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a")
	f.mu.Lock()
	f.startErr = errors.New("boom")
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := m.Acquire(ctx, "a", ""); err == nil {
		t.Fatal("want an error")
	}
	if n := f.get(&f.starts); n != 1 {
		t.Fatalf("%d starts within 500 ms; the 2 s back-off is not respected", n)
	}
}

func TestRollingUpdateInPlaceDropsNothing(t *testing.T) {
	m, _ := setup(t, policy.ModeTiered, "a")
	first := acquire(t, m, "a", "")
	first.Release()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				l, err := m.Acquire(ctx, "a", "")
				cancel()
				if err != nil {
					t.Errorf("dropped: %v", err)
					return
				}
				time.Sleep(time.Millisecond)
				l.Release()
			}
		})
	}
	m.Upsert(testSpec("a", "v2"))
	eventually(t, "only the new revision runs", func() bool {
		s := m.Snapshot()[0]
		return s.Updated == 1 && len(s.Replicas) == 1 && s.State == policy.Hot && s.Replicas[0].ID != first.Replica
	})
	close(stop)
	wg.Wait()
}

func TestRemoveFailsWaitersAndAdoptRestores(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a", "b")
	f.mu.Lock()
	f.hold = make(chan struct{})
	f.mu.Unlock()
	errc := make(chan error, 1)
	go func() { _, err := m.Acquire(context.Background(), "a", ""); errc <- err }()
	eventually(t, "a is starting", func() bool { return state(m, "a") == policy.Starting })
	m.Remove("a")
	if err := <-errc; !errors.Is(err, ErrUnknownModel) {
		t.Fatalf("err = %v", err)
	}
	close(f.hold)
	eventually(t, "a is gone", func() bool { return state(m, "a") == "" })
	m.Adopt("b", "b-1", "v1", "http://b-1", policy.Warm)
	l := acquire(t, m, "b", "")
	defer l.Release()
	if l.Replica != "b-1" || l.Tier != "WARM" {
		t.Fatalf("adopted pod was not used: %+v", l.Grant)
	}
}

func TestManyModelsUnderLoad(t *testing.T) {
	m, f := setup(t, policy.ModeTiered, "a", "b", "c", "d")
	var wg sync.WaitGroup
	for i := range 80 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			l, err := m.Acquire(ctx, string(rune('a'+i%4)), "")
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				return
			}
			time.Sleep(time.Duration(i%7) * time.Millisecond)
			l.Release()
		})
	}
	wg.Wait()
	if f.maxGPU > 1 {
		t.Fatalf("%d sleeps/wakes ran at the same time", f.maxGPU)
	}
	for _, e := range m.Events(0) {
		if e.Rule == "sleep-failed" || e.Rule == "wake-failed" {
			t.Fatal(fmt.Sprint(e))
		}
	}
}
