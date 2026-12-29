package leaseapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kube-hibernate/internal/policy"
	"kube-hibernate/internal/tier"
)

type exec struct{}

func (exec) Start(context.Context, tier.Spec, string) (tier.Ready, error) {
	return tier.Ready{Endpoint: "http://pod"}, nil
}
func (exec) Sleep(context.Context, string, string) error { return nil }
func (exec) Wake(context.Context, string, string) error  { return nil }
func (exec) Stop(context.Context, string) error          { return nil }
func (exec) Healthy(context.Context, string) error       { return nil }

func TestLeaseLivesAsLongAsTheConnection(t *testing.T) {
	m := tier.New(exec{}, tier.Options{Policy: policy.Config{Mode: policy.ModeTiered, GPUBudgetMiB: 10, RAMBudgetMiB: 10, MaxStarts: 1}}, nil, nil)
	m.Upsert(tier.Spec{Name: "a", ModelName: "a", Policy: policy.Model{HotMiB: 5, RAMMiB: 5, Max: 1, TargetInFlight: 1, HotIdle: time.Hour}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = m.Run(ctx) }()
	srv := httptest.NewServer(Handler(m))
	defer srv.Close()
	c := &Client{Base: srv.URL, HTTP: srv.Client()}

	wait, stop := context.WithTimeout(t.Context(), 3*time.Second)
	g, release, err := c.Acquire(wait, "a", "")
	if err != nil || g.Endpoint != "http://pod" || g.Tier != "COLD" {
		t.Fatalf("%+v %v", g, err)
	}
	stop() // the end of the wait limit must not end the lease
	time.Sleep(50 * time.Millisecond)
	if n := m.Snapshot()[0].InFlight; n != 1 {
		t.Fatalf("inFlight = %d while the lease is held", n)
	}
	release()
	for i := 0; m.Snapshot()[0].InFlight != 0; i++ {
		if i > 200 {
			t.Fatal("lease was not released")
		}
		time.Sleep(10 * time.Millisecond)
	}

	_, _, err = c.Acquire(t.Context(), "nope", "")
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusNotFound {
		t.Fatalf("err = %v", err)
	}
	if names, err := c.Models(t.Context()); err != nil || len(names) != 1 {
		t.Fatalf("models = %v %v", names, err)
	}
}
