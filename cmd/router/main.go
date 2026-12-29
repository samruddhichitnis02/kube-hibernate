// The router: one OpenAI-compatible endpoint for all models.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"kube-hibernate/internal/leaseapi"
	"kube-hibernate/internal/router"
)

func main() {
	addr := flag.String("addr", ":8000", "public API")
	metricsAddr := flag.String("metrics-addr", ":8080", "Prometheus metrics")
	operator := flag.String("operator", "http://operator:9090", "internal lease API of the operator")
	wait := flag.Duration("wait-timeout", 3*time.Minute, "how long a request may be held for a model")
	flag.Parse()

	reg := prometheus.NewRegistry()
	leases := &leaseapi.Client{Base: *operator, HTTP: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}}
	srv := &http.Server{Addr: *addr, Handler: router.New(leases, *wait, reg), ReadHeaderTimeout: 5 * time.Second}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	msrv := &http.Server{Addr: *metricsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	errc := make(chan error, 2)
	go func() { errc <- srv.ListenAndServe() }()
	go func() { errc <- msrv.ListenAndServe() }()
	slog.Info("router is running", "addr", *addr, "operator", *operator)
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server failed", "err", err)
			stop()
			os.Exit(1)
		}
	case <-ctx.Done():
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = srv.Shutdown(c) // let running requests finish
	}
	stop()
}
