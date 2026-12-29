// The GPU exporter publishes nvidia-smi readings as Prometheus metrics.
// NVIDIA's DCGM exporter does not support WSL2, so this small program replaces it.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

var names = []string{"kh_gpu_memory_used_mib", "kh_gpu_memory_total_mib", "kh_gpu_utilization_percent", "kh_gpu_power_watts", "kh_gpu_temperature_celsius"}

func parse(line string) string {
	var b strings.Builder
	for i, f := range strings.Split(strings.TrimSpace(line), ",") {
		if v, err := strconv.ParseFloat(strings.TrimSpace(f), 64); err == nil && i < len(names) {
			fmt.Fprintf(&b, "# TYPE %s gauge\n%s %g\n", names[i], names[i], v)
		}
	}
	return b.String()
}

func main() {
	addr := flag.String("addr", ":9400", "listen address")
	flag.Parse()
	http.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=memory.used,memory.total,utilization.gpu,power.draw,temperature.gpu", "--format=csv,noheader,nounits").Output()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, parse(string(out)))
	})
	srv := &http.Server{Addr: *addr, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
