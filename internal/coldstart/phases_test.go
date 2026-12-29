package coldstart

import (
	"math"
	"testing"
	"time"
)

func TestPhasesFromRealLogLines(t *testing.T) {
	var tr Tracker
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339Nano, s); return v }
	tr.Created(at("2026-12-28T21:20:24.0Z"))
	tr.Scheduled(at("2026-12-28T21:20:24.1Z"))
	for _, l := range []string{
		"2026-12-28T21:20:25.6Z KH_PHASE container_started",
		"garbage without a timestamp",
		"2026-12-28T21:21:01.0Z (EngineCore pid=51) INFO 12-29 05:21:01 [model_runner.py:472] Model loading took 0.92 GiB memory and 4.000000 seconds",
		"2026-12-28T21:21:21.5Z (EngineCore pid=51) INFO 12-29 05:21:21 [core.py:433] init engine (profile, create kv cache, warmup model) took 20.46 s (compilation: 15.00 s)",
	} {
		if tr.Complete() {
			t.Fatal("complete too early")
		}
		tr.Line(l)
	}
	tr.Ready(at("2026-12-28T21:21:23.0Z"))
	want := map[string]float64{Scheduling: .1, ContainerStart: 1.5, ProcessInit: 31.4, WeightLoading: 4, EngineInit: 20.5, ServerReady: 1.5}
	got, sum := tr.Phases(), 0.0
	for k, v := range want {
		if math.Abs(got[k]-v) > 1e-6 {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
		sum += got[k]
	}
	if math.Abs(sum-59) > 1e-6 {
		t.Errorf("phases sum to %v, want the full 59 s", sum)
	}
}
