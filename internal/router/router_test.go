package router

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kube-hibernate/internal/leaseapi"
	"kube-hibernate/internal/tier"
)

type fakeLeases struct {
	grants   []tier.Grant // handed out in order; the last one repeats
	err      error
	n        atomic.Int32
	released atomic.Int32
	exclude  atomic.Value
}

func (f *fakeLeases) Acquire(ctx context.Context, _, exclude string) (tier.Grant, func(), error) {
	if f.err != nil {
		if errors.Is(f.err, context.DeadlineExceeded) {
			<-ctx.Done()
		}
		return tier.Grant{}, nil, f.err
	}
	f.exclude.Store(exclude)
	i := int(f.n.Add(1)) - 1
	return f.grants[min(i, len(f.grants)-1)], func() { f.released.Add(1) }, nil
}
func (f *fakeLeases) Models(context.Context) ([]string, error) { return []string{"m"}, nil }

func post(t *testing.T, f *fakeLeases, body string) (*http.Response, string, error) {
	t.Helper()
	srv := httptest.NewServer(New(f, 100*time.Millisecond, prometheus.NewRegistry()))
	t.Cleanup(srv.Close)
	resp, err := http.Post(srv.URL+"/v1/completions", "application/json", strings.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

func backend(t *testing.T, h http.HandlerFunc) string {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

const body = `{"model":"m","prompt":"hi"}`

func TestForwardsAndReportsTier(t *testing.T) {
	ok := backend(t, func(w http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); _, _ = w.Write(b) })
	f := &fakeLeases{grants: []tier.Grant{{Endpoint: ok, Replica: "r1", Tier: "WARM", Wake: &tier.WakeInfo{ID: "w", WakeMs: 250}}}}
	resp, got, err := post(t, f, body)
	if err != nil || resp.StatusCode != 200 || got != body {
		t.Fatalf("%v %v %q", err, resp, got)
	}
	if resp.Header.Get("X-KH-Tier") != "WARM" || resp.Header.Get("X-KH-Wake-Ms") != "250.0" {
		t.Fatalf("headers %v", resp.Header)
	}
	if f.released.Load() != 1 {
		t.Fatal("lease was not released")
	}
}

func TestRetriesOnAnotherReplica(t *testing.T) {
	ok := backend(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "fine") })
	dead := backend(t, func(w http.ResponseWriter, _ *http.Request) { // answers headers, then dies before any data
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	f := &fakeLeases{grants: []tier.Grant{{Endpoint: "http://127.0.0.1:1", Replica: "gone"}, {Endpoint: dead, Replica: "dead"}, {Endpoint: ok, Replica: "good"}}}
	resp, got, err := post(t, f, body)
	if err != nil || got != "fine" || resp.Header.Get("X-KH-Retries") != "2" {
		t.Fatalf("%v %q %v", err, got, resp)
	}
	if f.exclude.Load() != "dead" || f.released.Load() != 3 {
		t.Fatalf("exclude=%v released=%d", f.exclude.Load(), f.released.Load())
	}
}

func TestBrokenStreamIsVisibleToTheClient(t *testing.T) {
	half := backend(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: part\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(20 * time.Millisecond)
		panic(http.ErrAbortHandler)
	})
	f := &fakeLeases{grants: []tier.Grant{{Endpoint: half, Replica: "r"}}}
	if _, got, err := post(t, f, body); err == nil {
		t.Fatalf("client saw a complete answer: %q", got)
	}
	if f.n.Load() != 1 {
		t.Fatal("a request must not be repeated after the client got data")
	}
}

func TestErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		err        error
		code       int
	}{
		{"no model", `{}`, nil, 400},
		{"unknown model", body, &leaseapi.StatusError{Code: 404}, 404},
		{"rejected", body, &leaseapi.StatusError{Code: 503}, 503},
		{"timeout", body, context.DeadlineExceeded, 504},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, _, err := post(t, &fakeLeases{err: tc.err}, tc.body)
			if err != nil || resp.StatusCode != tc.code {
				t.Fatalf("%v %v", err, resp)
			}
		})
	}
}

func TestSleepEndpointsAreNotExposed(t *testing.T) {
	rt := New(&fakeLeases{}, time.Second, prometheus.NewRegistry())
	for _, p := range []string{"/sleep", "/wake_up", "/is_sleeping", "/collective_rpc", "/internal/acquire"} {
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, httptest.NewRequest(http.MethodPost, p, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("%s answered %d", p, w.Code)
		}
	}
}
